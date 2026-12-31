package lease

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
)

// The levels of urgency a step may have. A step given none is normal.
const (
	UrgencyHigh   = "high"
	UrgencyNormal = "normal"
	UrgencyLow    = "low"
)

// Urgencies returns the levels of urgency, the most urgent first.
func Urgencies() []string { return []string{UrgencyHigh, UrgencyNormal, UrgencyLow} }

// urgencyRank orders the levels: the lower, the sooner. An unknown level,
// which Request refuses, would wait last.
func urgencyRank(u string) int {
	switch u {
	case UrgencyHigh:
		return 0
	case UrgencyNormal, "":
		return 1
	case UrgencyLow:
		return 2
	}
	return 3
}

// queueOrder orders queued leases: by level of urgency, then by age.
func queueOrder(a, b Lease) int {
	return cmp.Or(cmp.Compare(urgencyRank(a.Step.Urgency), urgencyRank(b.Step.Urgency)),
		a.RequestedAt.Compare(b.RequestedAt), cmp.Compare(a.ID, b.ID))
}

// Queue returns the queued leases in the order they get room: the most
// urgent first, and the oldest first among the equally urgent.
func (v *View) Queue() []Lease {
	var out []Lease
	for _, l := range v.leases {
		if l.State == Queued {
			out = append(out, *l)
		}
	}
	slices.SortFunc(out, queueOrder)
	return out
}

// Place returns the place of lease id in the queue, counted from 1, or 0
// for a lease that is not queued.
func (v *View) Place(id string) int {
	for i, l := range v.Queue() {
		if l.ID == id {
			return i + 1
		}
	}
	return 0
}

// ahead returns how many queued leases come before a new request of
// urgency u at now: those as urgent or more, since every one of them is
// older, but for those held back as able to wait, which nobody waits behind.
func (v *View) ahead(u string, now time.Time) int {
	n := 0
	for _, l := range v.leases {
		if l.State == Queued && !v.waits(*l, now) && urgencyRank(l.Step.Urgency) <= urgencyRank(u) {
			n++
		}
	}
	return n
}

// roomToQueue refuses one more queued lease for agent's step when the agent
// or its customer already has the policy's most waiting. The calls that may
// be held back are counted apart from all others, up to as many again, so
// neither takes the other's places.
func (v *View) roomToQueue(agent string, step Step) error {
	mine, all, held := 0, 0, v.policy.mayHold(step)
	for _, l := range v.leases {
		if l.State == Queued && v.policy.mayHold(l.Step) == held {
			all++
			if l.Agent == agent {
				mine++
			}
		}
	}
	most := v.policy.limits(v.customer)
	what := "waiting"
	if held {
		what = "calls that can wait"
	}
	switch {
	case mine >= most.QueuedPerAgent:
		return fmt.Errorf("%w: %s has %d %s, its most", ErrQueueFull, agent, mine, what)
	case all >= most.QueuedPerCustomer:
		return fmt.Errorf("%w: the customer has %d %s, its most", ErrQueueFull, all, what)
	}
	return nil
}

// aheadReason says why a step waits behind n others.
func aheadReason(n int) string {
	if n == 1 {
		return "1 step is ahead of it in the queue"
	}
	return fmt.Sprintf("%d steps are ahead of it in the queue", n)
}

// Admit grants customer c's queued leases that have room now, in queue
// order, with one event each, and returns how many. A lease further back
// that has room goes before one ahead of it that has none.
func (s *Service) Admit(ctx context.Context, c eventlog.CustomerID) (int, error) {
	n := 0
	for {
		events, err := s.logs.append(ctx, c, func(v *View) ([]eventlog.Event, error) {
			now := s.clock()
			for _, l := range v.Queue() {
				if d := v.admit(l, now); d.reason == "" {
					return []eventlog.Event{granted(c, l.ID, d, now.Add(s.lapse), now)}, nil
				}
			}
			return nil, nil
		}, func(*View) {})
		if err != nil {
			return n, fmt.Errorf("lease: admit: %w", err)
		}
		if len(events) == 0 {
			return n, nil
		}
		n++
	}
}
