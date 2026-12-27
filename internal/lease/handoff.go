package lease

import (
	"fmt"
	"maps"
	"slices"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
)

// Queue is a queue of another scheduler, such as Kueue's on Kubernetes, that
// takes leased steps: a lease holds it by its name, as it holds a machine,
// and a runner puts the step in it. That scheduler keeps the room of its own
// machines and decides when and where the step starts; the lease, its limits
// and its step's size stay the broker's.
type Queue struct {
	// Kinds are the kinds of step that go to it, in place of a machine.
	Kinds []string
	// Customers are whose steps it takes; empty means everyone's.
	Customers []eventlog.CustomerID
}

func (q Queue) takes(c eventlog.CustomerID, kind string) bool {
	return slices.Contains(q.Kinds, kind) && (len(q.Customers) == 0 || slices.Contains(q.Customers, c))
}

func (q Queue) check(name string) error {
	if !dnsName.MatchString(name) {
		return fmt.Errorf("lease: %q is not a queue's name", name)
	}
	if len(q.Kinds) == 0 {
		return fmt.Errorf("lease: queue %s takes no kind of step", name)
	}
	for _, k := range q.Kinds {
		if k == "model_call" || !slices.Contains(kinds, k) {
			return fmt.Errorf("lease: queue %s takes %q, which is no kind of step that runs on a machine", name, k)
		}
	}
	return nil
}

// admitQueue picks the queue that takes the customer's steps of kind and holds
// the fewest of its leases, if any does. It holds no step back: how much room
// there is, that queue's scheduler knows and the broker does not.
func (v *View) admitQueue(kind string, size Room) (decision, bool) {
	held := map[string]int{}
	for _, l := range v.open {
		if l.State.HoldsRoom() {
			held[l.Machine]++
		}
	}
	best := ""
	for _, name := range slices.Sorted(maps.Keys(v.policy.Queues)) {
		if v.policy.Queues[name].takes(v.customer, kind) && (best == "" || held[name] < held[best]) {
			best = name
		}
	}
	return decision{machine: best, queue: true, room: size}, best != ""
}
