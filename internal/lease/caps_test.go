package lease

import (
	"errors"
	"strings"
	"testing"

	"github.com/marcelomatao/dispatchyard/internal/store/memory"
)

// The node agent of the machine a lease holds starts its step and gets
// the room admission held as its cap, then records the step's peak once;
// another machine can do neither, and a lease that never started cannot
// be measured.
func TestStartOnAndMeasured(t *testing.T) {
	clock := &testClock{now: t0}
	store := memory.New()
	h := session(t, store, clock, "build-bot")
	floors := DefaultPolicy()
	floor := floors.Floors[testStep().Kind]
	svc := NewService(store, Options{Clock: clock.Now})
	l, err := svc.Request(t.Context(), h, testStep(), Amounts{MemoryBytes: floor.MemoryBytes + 100})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Grant(t.Context(), acme, l.ID, "builder-1", ""); err != nil && !errors.Is(err, ErrMove) {
		t.Fatal(err)
	}
	if err := svc.Measured(t.Context(), acme, "builder-1", l.ID, 42); !errors.Is(err, ErrMove) {
		t.Errorf("a lease that never started measured: %v, want ErrMove", err)
	}
	if _, _, err := svc.StartOn(t.Context(), acme, "builder-2", l.ID, ""); !errors.Is(err, ErrNoLease) {
		t.Errorf("another machine started it: %v, want ErrNoLease", err)
	}
	got, limit, err := svc.StartOn(t.Context(), acme, "builder-1", l.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	if got.State != Running || limit.MemoryBytes != floor.MemoryBytes+100 {
		t.Errorf("StartOn = %s with cap %+v", got.State, limit)
	}
	if _, _, err := svc.StartOn(t.Context(), acme, "builder-1", l.ID, ""); !errors.Is(err, ErrMove) {
		t.Errorf("started twice: %v, want ErrMove", err)
	}
	if err := svc.Measured(t.Context(), acme, "builder-2", l.ID, 42); !errors.Is(err, ErrNoLease) {
		t.Errorf("another machine measured it: %v, want ErrNoLease", err)
	}
	if err := svc.Measured(t.Context(), acme, "builder-1", l.ID, 4096); err != nil {
		t.Fatal(err)
	}
	if err := svc.MeasuredUse(t.Context(), acme, "builder-1", l.ID, 1); !errors.Is(err, ErrMove) {
		t.Errorf("measured twice: %v, want ErrMove", err)
	}
	if err := svc.Read(t.Context(), acme, func(v *View) { got, _ = v.Lease(l.ID) }); err != nil || got.Peak == nil || *got.Peak != 4096 ||
		got.PeakWithoutCaches {
		t.Errorf("the peak in the view: %+v, %v", got, err)
	}
}

// A peak measured without the caches that can be taken back says so in the
// view.
func TestMeasuredUse(t *testing.T) {
	clock, store := &testClock{now: t0}, memory.New()
	h, svc := session(t, store, clock, "build-bot"), NewService(store, Options{Clock: clock.Now})
	l, err := svc.Request(t.Context(), h, testStep(), Amounts{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Grant(t.Context(), acme, l.ID, "builder-1", ""); err != nil {
		t.Fatal(err)
	}
	if _, _, err := svc.StartOn(t.Context(), acme, "builder-1", l.ID, ""); err != nil {
		t.Fatal(err)
	}
	if err := svc.MeasuredUse(t.Context(), acme, "builder-1", l.ID, 4096); err != nil {
		t.Fatal(err)
	}
	if err := svc.Read(t.Context(), acme, func(v *View) { l, _ = v.Lease(l.ID) }); err != nil || l.Peak == nil || *l.Peak != 4096 ||
		!l.PeakWithoutCaches {
		t.Errorf("the lease: %+v, %v", l, err)
	}
}

// A step sent to the broker for a runner starts its own agent's granted
// machine lease, by the runner, with the same cap as a node agent's.
func TestStartOnRunner(t *testing.T) {
	clock := &testClock{now: t0}
	store := memory.New()
	h := session(t, store, clock, "build-bot")
	other := session(t, store, clock, "docs-bot")
	floor := DefaultPolicy().Floors[testStep().Kind]
	svc := NewService(store, Options{Clock: clock.Now})
	l, err := svc.Request(t.Context(), h, testStep(), Amounts{MemoryBytes: floor.MemoryBytes + 100})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := svc.StartOnRunner(t.Context(), h, "ssh", "builder-1", l.ID); !errors.Is(err, ErrMove) {
		t.Errorf("a lease not granted: %v, want ErrMove", err)
	}
	if _, err := svc.Grant(t.Context(), acme, l.ID, "builder-1", ""); err != nil && !errors.Is(err, ErrMove) {
		t.Fatal(err)
	}
	if _, _, err := svc.StartOnRunner(t.Context(), h, "ssh", "builder-2", l.ID); !errors.Is(err, ErrMove) {
		t.Errorf("started as on another machine: %v, want ErrMove", err)
	}
	if _, _, err := svc.StartOnRunner(t.Context(), other, "ssh", "builder-1", l.ID); !errors.Is(err, ErrNoLease) {
		t.Errorf("another agent started it: %v, want ErrNoLease", err)
	}
	got, limit, err := svc.StartOnRunner(t.Context(), h, "ssh", "builder-1", l.ID)
	if err != nil || got.State != Running || limit.MemoryBytes != floor.MemoryBytes+100 {
		t.Fatalf("StartOnRunner = %+v, %+v, %v", got, limit, err)
	}
	if _, _, err := svc.StartOnRunner(t.Context(), h, "ssh", "builder-1", l.ID); !errors.Is(err, ErrMove) {
		t.Errorf("started twice: %v, want ErrMove", err)
	}
	acct, err := svc.Request(t.Context(), h, Step{Kind: "model_call", Repo: "r", Command: "c"}, Amounts{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Grant(t.Context(), acme, acct.ID, "", "openai"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := svc.StartOnRunner(t.Context(), h, "ssh", "", acct.ID); !errors.Is(err, ErrMove) {
		t.Errorf("a model call's lease: %v, want ErrMove", err)
	}
}

// A lease requested with a start token starts on its machine only with
// that token; the log keeps only the token's hash.
func TestStartOnNeedsTheStartToken(t *testing.T) {
	clock := &testClock{now: t0}
	store := memory.New()
	h := session(t, store, clock, "build-bot")
	svc := NewService(store, Options{Clock: clock.Now})
	l, token, err := svc.RequestStartable(t.Context(), h, testStep(), Amounts{})
	if err != nil {
		t.Fatal(err)
	}
	_, otherToken, err := svc.RequestStartable(t.Context(), h, testStep(), Amounts{})
	if err != nil || token == "" || otherToken == token {
		t.Fatalf("tokens %q and %q, %v", token, otherToken, err)
	}
	if l.StartHash == "" || strings.Contains(l.StartHash, token) {
		t.Errorf("the lease keeps %q for its token %q", l.StartHash, token)
	}
	if _, err := svc.Grant(t.Context(), acme, l.ID, "builder-1", ""); err != nil && !errors.Is(err, ErrMove) {
		t.Fatal(err)
	}
	for _, wrong := range []string{"", otherToken, token + "x"} {
		if _, _, err := svc.StartOn(t.Context(), acme, "builder-1", l.ID, wrong); !errors.Is(err, ErrStartToken) {
			t.Errorf("start with %q: %v, want ErrStartToken", wrong, err)
		}
	}
	if got, _, err := svc.StartOn(t.Context(), acme, "builder-1", l.ID, token); err != nil || got.State != Running {
		t.Fatalf("start with its token: %+v, %v", got, err)
	}
	events, err := store.Read(t.Context(), acme, 0, 1000)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range events {
		if strings.Contains(string(e.Data), token) || strings.Contains(string(e.Data), otherToken) {
			t.Errorf("event %s holds a start token: %s", e.Type, e.Data)
		}
	}
}
