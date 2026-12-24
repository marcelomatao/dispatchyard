package lease

import (
	"context"
	"fmt"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
)

// AskOwners asks the owner of each of customer c's leases whose session
// stopped its heartbeats what happened, once for each silence, and returns
// how many it asked. It never moves a lease: a silent agent's lease is
// held until its owner releases it, or the agent heartbeats again.
func (s *Service) AskOwners(ctx context.Context, c eventlog.CustomerID) (int, error) {
	events, err := s.logs.append(ctx, c, func(v *View) ([]eventlog.Event, error) {
		now := s.clock()
		var events []eventlog.Event
		for _, l := range v.Silent() {
			events = append(events, ownerAsked(c, l.ID, ReasonSilent, now))
		}
		return events, nil
	}, func(*View) {})
	if err != nil {
		return 0, fmt.Errorf("lease: ask the owners: %w", err)
	}
	return len(events), nil
}

// Keep records actor's answer, for the owner of customer c's lease id,
// that its step goes on and the lease stays held. A lease whose owner was
// not asked gives ErrMove. may says whether actor may answer for the
// lease's owner, checked against the lease as the log has it; without it,
// or when it says no, the answer is refused with ErrNotOwner.
func (s *Service) Keep(ctx context.Context, c eventlog.CustomerID, actor, id string, may func(Lease) bool) (Lease, error) {
	return s.answer(ctx, c, actor, id, "keep", may, func(v *View, l Lease) (eventlog.Event, error) {
		if l.Asked == "" {
			return eventlog.Event{}, fmt.Errorf("%w: the owner of lease %s was not asked", ErrMove, id)
		}
		return kept(c, actor, id, s.clock()), nil
	})
}

// ReleaseFor releases customer c's lease id on actor's word, for its
// owner, once the owner was asked about it, as Keep does: a lease whose
// agent is heard from is the agent's to release. may is as Keep's.
func (s *Service) ReleaseFor(ctx context.Context, c eventlog.CustomerID, actor, id string, may func(Lease) bool) (Lease, error) {
	return s.answer(ctx, c, actor, id, "release", may, func(v *View, l Lease) (eventlog.Event, error) {
		if l.Asked == "" {
			return eventlog.Event{}, fmt.Errorf("%w: the owner of lease %s was not asked", ErrMove, id)
		}
		if !l.State.CanMoveTo(Released) {
			return eventlog.Event{}, fmt.Errorf("%w: lease %s is %s", ErrMove, id, l.State)
		}
		return released(c, actor, id, ReasonOwner, Amounts{}, s.clock()), nil
	})
}

// answer records one answer of actor's for the owner of customer c's
// lease id, with the event next makes, and returns the lease after it.
func (s *Service) answer(ctx context.Context, c eventlog.CustomerID, actor, id, what string,
	may func(Lease) bool, next func(*View, Lease) (eventlog.Event, error)) (Lease, error) {
	if actor == "" {
		return Lease{}, fmt.Errorf("lease: %s: %w: no one answers", what, ErrInvalid)
	}
	var out Lease
	_, err := s.logs.append(ctx, c, func(v *View) ([]eventlog.Event, error) {
		l, ok := v.Lease(id)
		if !ok {
			return nil, ErrNoLease
		}
		if may == nil || !may(l) {
			return nil, fmt.Errorf("%w: lease %s", ErrNotOwner, id)
		}
		e, err := next(v, l)
		if err != nil {
			return nil, err
		}
		return []eventlog.Event{e}, nil
	}, func(v *View) { out, _ = v.Lease(id) })
	if err != nil {
		return Lease{}, fmt.Errorf("lease: %s: %w", what, err)
	}
	return out, nil
}
