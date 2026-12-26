package lease

import (
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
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
	if err := svc.Placed(t.Context(), acme, "kubernetes", "builders", first.ID, Pod{UID: testPod, Node: "pool-7"}); err != nil {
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
