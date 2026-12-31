package lease

import (
	"errors"
	"testing"

	"github.com/marcelomatao/dispatchyard/internal/store/memory"
)

const testPod = "3f6c1a2b-9d4e-4f5a-8b7c-0d1e2f3a4b5c"

// A running lease's pod is recorded once, by its runner, and its node
// agent finds it with the memory to hold it at; nothing else is placed.
func TestPlacedRecordsARunningLeasesPod(t *testing.T) {
	clock := &testClock{now: t0}
	store := memory.New()
	h := session(t, store, clock, "build-bot")
	svc := NewService(store, Options{Clock: clock.Now})
	floor := DefaultPolicy().Floors[testStep().Kind]
	l, err := svc.Request(t.Context(), h, testStep(), Amounts{MemoryBytes: floor.MemoryBytes + 100})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Grant(t.Context(), acme, l.ID, "node-1", ""); err != nil && !errors.Is(err, ErrMove) {
		t.Fatal(err)
	}
	if err := svc.Placed(t.Context(), acme, "kubernetes", "node-1", l.ID, Pod{UID: testPod}); !errors.Is(err, ErrMove) {
		t.Errorf("a lease not running: %v, want ErrMove", err)
	}
	if _, _, err := svc.StartOnRunner(t.Context(), h, "kubernetes", "node-1", l.ID); err != nil {
		t.Fatal(err)
	}
	for what, c := range map[string]struct {
		machine string
		pod     Pod
		want    error
	}{
		"another machine":  {"node-2", Pod{UID: testPod}, ErrNoLease},
		"no pod uid":       {"node-1", Pod{UID: "../../etc"}, ErrInvalid},
		"an upper-case id": {"node-1", Pod{UID: "3F6C1A2B-9D4E-4F5A-8B7C-0D1E2F3A4B5C"}, ErrInvalid},
		"no node's name":   {"node-1", Pod{UID: testPod, Node: "../node"}, ErrInvalid},
	} {
		if err := svc.Placed(t.Context(), acme, "kubernetes", c.machine, l.ID, c.pod); !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", what, err, c.want)
		}
	}
	if err := svc.Placed(t.Context(), acme, "kubernetes", "node-1", l.ID, Pod{UID: testPod}); err != nil {
		t.Fatal(err)
	}
	if err := svc.Placed(t.Context(), acme, "kubernetes", "node-1", l.ID, Pod{UID: testPod}); !errors.Is(err, ErrMove) {
		t.Errorf("placed twice: %v, want ErrMove", err)
	}
	got, err := svc.PodsOn(t.Context(), acme, "node-1")
	if err != nil || len(got) != 1 || got[0].LeaseID != l.ID || got[0].PodUID != testPod || got[0].MemoryBytes != floor.MemoryBytes+100 {
		t.Errorf("PodsOn = %+v, %v", got, err)
	}
	if got, _ := svc.PodsOn(t.Context(), acme, "node-2"); len(got) != 0 {
		t.Errorf("another node's pods: %+v", got)
	}
	if _, err := svc.Release(t.Context(), h, l.ID, Amounts{}, Change{}); err != nil {
		t.Fatal(err)
	}
	if got, _ := svc.PodsOn(t.Context(), acme, "node-1"); len(got) != 0 {
		t.Errorf("a released lease's pod is still held: %+v", got)
	}
}
