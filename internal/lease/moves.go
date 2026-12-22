package lease

import (
	"context"
	"fmt"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
)

// Queue moves customer c's lease id to queued: there is no room for it
// yet, for reason.
func (s *Service) Queue(ctx context.Context, c eventlog.CustomerID, id, reason string) (Lease, error) {
	return s.move(ctx, c, id, Queued, func(Lease) eventlog.Event { return queued(c, id, reason, s.clock()) })
}

// Grant moves customer c's lease id to granted, holding machine or
// account (one of them, the other empty), until the grant lapses unless
// its step starts first.
func (s *Service) Grant(ctx context.Context, c eventlog.CustomerID, id, machine, account string) (Lease, error) {
	if (machine == "") == (account == "") {
		return Lease{}, fmt.Errorf("%w: a grant holds one machine or one account", ErrInvalid)
	}
	return s.move(ctx, c, id, Granted, func(Lease) eventlog.Event {
		now := s.clock()
		return granted(c, id, machine, account, now.Add(s.lapse), now)
	})
}

// Start moves customer c's granted lease id to running, by actor: its
// step started.
func (s *Service) Start(ctx context.Context, c eventlog.CustomerID, actor, id string) (Lease, error) {
	return s.move(ctx, c, id, Running, func(Lease) eventlog.Event { return started(c, actor, id, s.clock()) })
}

// Release hands back the room of h's own lease id, with what its step
// used, if known. A lease that is not h's agent's gives ErrNoLease.
func (s *Service) Release(ctx context.Context, h Holder, id string, used Amounts) (Lease, error) {
	var out Lease
	_, err := s.logs.append(ctx, h.Customer, func(v *View) ([]eventlog.Event, error) {
		l, ok := v.Lease(id)
		if !ok || l.Agent != h.Agent {
			return nil, ErrNoLease
		}
		if !l.State.CanMoveTo(Released) {
			return nil, fmt.Errorf("%w: lease %s is %s", ErrMove, id, l.State)
		}
		return []eventlog.Event{released(h.Customer, "agent:"+h.Agent, id, ReasonReleased, used, s.clock())}, nil
	}, func(v *View) { out, _ = v.Lease(id) })
	if err != nil {
		return Lease{}, fmt.Errorf("lease: release: %w", err)
	}
	return out, nil
}

// Lapse releases customer c's grants whose step has not started by the
// time they lapse, with one event each, and returns how many.
func (s *Service) Lapse(ctx context.Context, c eventlog.CustomerID) (int, error) {
	events, err := s.logs.append(ctx, c, func(v *View) ([]eventlog.Event, error) {
		now := s.clock()
		var events []eventlog.Event
		for _, l := range v.Lapsed(now) {
			events = append(events, released(c, brokerActor, l.ID, ReasonLapsed, Amounts{}, now))
		}
		return events, nil
	}, func(*View) {})
	if err != nil {
		return 0, fmt.Errorf("lease: lapse: %w", err)
	}
	return len(events), nil
}

// move makes one broker move of customer c's lease id to to, with the
// event next makes from the lease, and returns the lease after it.
func (s *Service) move(ctx context.Context, c eventlog.CustomerID, id string, to State,
	next func(Lease) eventlog.Event) (Lease, error) {
	var out Lease
	_, err := s.logs.append(ctx, c, func(v *View) ([]eventlog.Event, error) {
		l, ok := v.Lease(id)
		if !ok {
			return nil, ErrNoLease
		}
		if !l.State.CanMoveTo(to) {
			return nil, fmt.Errorf("%w: lease %s is %s, not to be %s", ErrMove, id, l.State, to)
		}
		return []eventlog.Event{next(l)}, nil
	}, func(v *View) { out, _ = v.Lease(id) })
	if err != nil {
		return Lease{}, fmt.Errorf("lease: %s: %w", to, err)
	}
	return out, nil
}
