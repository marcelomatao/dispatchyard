package lease

import (
	"errors"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/resource"
	"github.com/marcelomatao/dispatchyard/internal/store/memory"
)

// A kind of step that the policy gives to a queue goes there at once, though
// no machine has room; every other goes to a machine. The limits on leases
// still hold, and the step's size is its lease's.
func TestAStepGoesToAQueueInPlaceOfAMachine(t *testing.T) {
	clock := &testClock{now: t0}
	store := memory.New()
	h := session(t, store, clock, "build-bot")
	p := DefaultPolicy()
	p.PerAgent = 3
	p.Queues = map[string]Queue{"builders": {Kinds: []string{"build", "test"}}, "slow": {Kinds: []string{"build"}},
		"theirs": {Kinds: []string{"build", "render"}, Customers: []eventlog.CustomerID{"globex"}}}
	if err := p.Check(); err != nil {
		t.Fatal(err)
	}
	svc := NewService(store, Options{Clock: clock.Now, Policy: p})
	ask := func(kind string) Lease {
		l, err := svc.Request(t.Context(), h, Step{Kind: kind, Repo: "web", Command: "make"}, Amounts{})
		if err != nil {
			t.Fatal(err)
		}
		return l
	}
	first := ask("build")
	if first.State != Granted || first.Machine != "builders" || first.Room.MemoryBytes != p.Floors["build"].MemoryBytes {
		t.Errorf("a build: %+v", first)
	}
	if l := ask("build"); l.Machine != "slow" {
		t.Errorf("a second build went to %q, not to the queue that holds the fewest", l.Machine)
	}
	if l := ask("render"); l.State != Queued {
		t.Errorf("a render took another customer's queue: %+v", l)
	}
	if l := ask("test"); l.State != Queued { // renders are ahead of it, as for any lease
		t.Errorf("a test went ahead of the queue: %+v", l)
	}

	// Its pod is on a node of the queue's, whose agent holds and measures it.
	if _, _, err := svc.StartOnRunner(t.Context(), h, "kubernetes", "builders", first.ID); err != nil {
		t.Fatal(err)
	}
	clock.now = t0.Add(time.Minute)
	// No node agent of acme's is there: its pod needs a memory limit of its own.
	if err := svc.Placed(t.Context(), acme, "kubernetes", "builders", first.ID, Pod{UID: testPod, Node: "pool-7"}); !errors.Is(err, ErrInvalid) {
		t.Errorf("a pod that nothing holds: %v, want ErrInvalid", err)
	}
	if err := svc.Placed(t.Context(), acme, "kubernetes", "builders", first.ID, Pod{UID: testPod, Node: "pool-7", Limited: true}); err != nil {
		t.Fatal(err)
	}
	for _, node := range []string{"pool-7", "builders"} {
		if got, err := svc.PodsOn(t.Context(), acme, node); err != nil || len(got) != 1 || got[0].PodUID != testPod {
			t.Errorf("the pods on %s: %+v, %v", node, got, err)
		}
	}
	if err := svc.Measured(t.Context(), acme, "pool-8", first.ID, 5); err == nil {
		t.Error("a node that does not run the step measured it")
	}
	if err := svc.Measured(t.Context(), acme, "pool-7", first.ID, 5); err != nil {
		t.Error(err)
	}
}

// queuedBuilds returns a service whose builds go to the queue builders, the clock and
// the log, and what asks for a build and starts it there.
func queuedBuilds(t *testing.T) (*Service, *testClock, *memory.Store, func() Lease) {
	t.Helper()
	clock, store := &testClock{now: t0}, memory.New()
	h := session(t, store, clock, "build-bot")
	p := DefaultPolicy()
	p.Queues = map[string]Queue{"builders": {Kinds: []string{"build"}}}
	svc := NewService(store, Options{Clock: clock.Now, Policy: p})
	return svc, clock, store, func() Lease {
		t.Helper()
		l, err := svc.Request(t.Context(), h, Step{Kind: "build", Repo: "web", Command: "make"}, Amounts{})
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := svc.StartOnRunner(t.Context(), h, "kubernetes", "builders", l.ID); err != nil {
			t.Fatal(err)
		}
		return l
	}
}

// The step of a lease on a queue runs from when it is in its pod: what it
// waited is no part of its run, and one that never got a pod never ran.
func TestTheWaitInAQueueIsNoPartOfTheRun(t *testing.T) {
	svc, clock, _, start := queuedBuilds(t)
	ran, waited := start(), start()
	clock.Advance(2 * time.Hour)
	if err := svc.Placed(t.Context(), acme, "kubernetes", "builders", ran.ID, Pod{UID: testPod, Node: "pool-7", Limited: true}); err != nil {
		t.Fatal(err)
	}
	clock.Advance(time.Minute)
	if err := svc.OutcomeOn(t.Context(), acme, "kubernetes", "builders", ran.ID, Succeeded); err != nil {
		t.Fatal(err)
	}
	if l := lease(t, svc, ran.ID); l.EndedAt.Sub(l.StartedAt) != time.Minute {
		t.Errorf("ran from %s to %s, want a minute", l.StartedAt, l.EndedAt)
	}
	if err := svc.OutcomeOn(t.Context(), acme, "kubernetes", "builders", waited.ID, Failed); !errors.Is(err, ErrMove) {
		t.Errorf("the outcome of a step that only waited: %v, want ErrMove", err)
	}
	if l := lease(t, svc, waited.ID); l.State != Running || !l.StartedAt.IsZero() {
		t.Errorf("a step that only waited: %s, from %s", l.State, l.StartedAt)
	}
}

// The step of a lease on a queue is held by a limit of its pod, or by the
// node agent of its customer on the node it is on; with neither it is not
// placed.
func TestAQueuedStepsPodIsHeld(t *testing.T) {
	svc, clock, store, start := queuedBuilds(t)
	room := resource.Amount{Total: 1 << 30, Free: 1 << 30}
	if err := resource.NewService(store, clock.Now).ReportMachine(t.Context(), acme, "machine:ours",
		resource.Machine{Name: "ours", Memory: room, Disk: room}); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		pod  Pod
		want error
	}{
		{Pod{Node: "ours"}, nil},
		{Pod{Node: "theirs"}, ErrInvalid},
		{Pod{Node: "theirs", Limited: true}, nil},
		{Pod{}, ErrInvalid},
	} {
		pod := c.pod
		pod.UID = testPod
		if err := svc.Placed(t.Context(), acme, "kubernetes", "builders", start().ID, pod); !errors.Is(err, c.want) {
			t.Errorf("%+v: %v, want %v", c.pod, err, c.want)
		}
	}
}

func TestAPolicysQueuesAreChecked(t *testing.T) {
	for name, q := range map[string]Queue{"Builders": {Kinds: []string{"build"}}, "none": {}, "calls": {Kinds: []string{"model_call"}},
		"odd": {Kinds: []string{"deploy"}}} {
		p := DefaultPolicy()
		p.Queues = map[string]Queue{name: q}
		if err := p.Check(); err == nil {
			t.Errorf("a policy with queue %s: %+v", name, q)
		}
	}
}
