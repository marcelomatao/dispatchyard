package lease

import (
	"context"
	"fmt"
	"slices"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
)

// ReasonTight is why a lease is taken back: its machine got tight.
const ReasonTight = "its machine got tight; hold or stop the step, then release the lease"

// TakeBack takes back, on each of customer c's tight machines, the lease
// granted last, when none of its leases is taken back already, and
// returns how many it took back. Taking back only tells the step's owner
// to hold or stop it: the broker sends nothing to the step, and the lease
// holds its room until its agent or owner releases it. One lease at a
// time is taken back from a machine, the one that has run the least.
func (s *Service) TakeBack(ctx context.Context, c eventlog.CustomerID) (int, error) {
	events, err := s.logs.append(ctx, c, func(v *View) ([]eventlog.Event, error) {
		now := s.clock()
		var events []eventlog.Event
		for _, l := range v.toTakeBack() {
			events = append(events, takenBack(c, l.ID, ReasonTight, now))
		}
		return events, nil
	}, func(*View) {})
	if err != nil {
		return 0, fmt.Errorf("lease: take back: %w", err)
	}
	return len(events), nil
}

// toTakeBack returns, for each tight machine none of whose leases is
// taken back, its granted or running lease granted last.
func (v *View) toTakeBack() []Lease {
	last := make(map[string]Lease)
	asked := make(map[string]bool)
	for _, l := range v.Leases() {
		if l.Machine == "" || !v.tight[l.Machine] || !l.State.HoldsRoom() {
			continue
		}
		if l.State == TakenBack {
			asked[l.Machine] = true
			continue
		}
		if p, ok := last[l.Machine]; !ok || !l.GrantedAt.Before(p.GrantedAt) {
			last[l.Machine] = l
		}
	}
	var out []Lease
	for m, l := range last {
		if !asked[m] {
			out = append(out, l)
		}
	}
	slices.SortFunc(out, func(a, b Lease) int { return a.RequestedAt.Compare(b.RequestedAt) })
	return out
}
