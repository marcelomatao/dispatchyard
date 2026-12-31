package lease

import (
	"context"
	"crypto/subtle"
	"fmt"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
)

// Grant moves customer c's queued lease id to granted, holding machine or
// account (one of them, the other empty), until the grant lapses unless
// its step starts first.
func (s *Service) Grant(ctx context.Context, c eventlog.CustomerID, id, machine, account string) (Lease, error) {
	if (machine == "") == (account == "") {
		return Lease{}, fmt.Errorf("%w: a grant holds one machine or one account", ErrInvalid)
	}
	var out Lease
	_, err := s.logs.append(ctx, c, func(v *View) ([]eventlog.Event, error) {
		l, ok := v.Lease(id)
		switch {
		case !ok:
			return nil, ErrNoLease
		case !l.State.CanMoveTo(Granted):
			return nil, fmt.Errorf("%w: lease %s is %s, not to be %s", ErrMove, id, l.State, Granted)
		}
		now, d := s.clock(), decision{machine: machine, account: account, room: v.size(l)}
		return []eventlog.Event{granted(c, id, d, now.Add(s.lapse), now)}, nil
	}, func(v *View) { out, _ = v.Lease(id) })
	if err != nil {
		return Lease{}, fmt.Errorf("lease: %s: %w", Granted, err)
	}
	return out, nil
}

// Start moves customer c's granted lease id to running, by actor: its
// step started.
func (s *Service) Start(ctx context.Context, c eventlog.CustomerID, actor, id string) (Lease, error) {
	return s.move(ctx, c, id, Running, func(Lease) eventlog.Event { return started(c, actor, id, s.clock()) })
}

// StartOn moves customer c's granted lease id to running, by the node
// agent of machine, the machine the grant holds: its step started under
// its cap. It returns the lease and its cap, the room admission held for
// it. A lease that does not hold machine gives ErrNoLease; one requested
// with a start token, started without that token, ErrStartToken.
func (s *Service) StartOn(ctx context.Context, c eventlog.CustomerID, machine, id, token string) (Lease, Amounts, error) {
	var out Lease
	var limit Amounts
	_, err := s.logs.append(ctx, c, func(v *View) ([]eventlog.Event, error) {
		l, ok := v.Lease(id)
		if !ok || machine == "" || l.Machine != machine {
			return nil, ErrNoLease
		}
		if l.StartHash != "" && subtle.ConstantTimeCompare([]byte(startHash(token)), []byte(l.StartHash)) != 1 {
			return nil, fmt.Errorf("%w: lease %s", ErrStartToken, id)
		}
		if !l.State.CanMoveTo(Running) {
			return nil, fmt.Errorf("%w: lease %s is %s, not to be %s", ErrMove, id, l.State, Running)
		}
		limit = Amounts{MemoryBytes: l.Room.MemoryBytes, DiskBytes: l.Room.DiskBytes}
		return []eventlog.Event{started(c, "machine:"+machine, id, s.clock())}, nil
	}, func(v *View) { out, _ = v.Lease(id) })
	if err != nil {
		return Lease{}, Amounts{}, fmt.Errorf("lease: start: %w", err)
	}
	return out, limit, nil
}

// Measured records the most memory the step of customer c's lease id
// used, as the node agent of machine, the machine the lease holds, or the
// runner there, measured it once the step ended. It may count file caches
// that the kernel can take back. A lease measured already gives
// ErrMove; one that does not hold machine, ErrNoLease.
func (s *Service) Measured(ctx context.Context, c eventlog.CustomerID, machine, id string, peak uint64) error {
	return s.measured(ctx, c, machine, id, peak, false /* withoutCaches */)
}

// MeasuredUse records as Measured does the most memory the step used
// without the caches that the kernel can take back.
func (s *Service) MeasuredUse(ctx context.Context, c eventlog.CustomerID, machine, id string, peak uint64) error {
	return s.measured(ctx, c, machine, id, peak, true /* withoutCaches */)
}

func (s *Service) measured(ctx context.Context, c eventlog.CustomerID, machine, id string, peak uint64, withoutCaches bool) error {
	_, err := s.logs.append(ctx, c, func(v *View) ([]eventlog.Event, error) {
		l, ok := v.Lease(id)
		switch {
		case !ok || machine == "" || l.Machine != machine:
			return nil, ErrNoLease
		case l.Peak != nil:
			return nil, fmt.Errorf("%w: lease %s is measured already", ErrMove, id)
		case l.State == Granted || l.State == Requested || l.State == Queued:
			return nil, fmt.Errorf("%w: lease %s is %s: its step never started", ErrMove, id, l.State)
		}
		return []eventlog.Event{measured(c, machine, id, peak, withoutCaches, s.clock())}, nil
	}, func(*View) {})
	if err != nil {
		return fmt.Errorf("lease: measured: %w", err)
	}
	return nil
}

// Release hands back the room of h's own lease id, with what its step
// used and the size of the change it made, as far as the agent knows
// them. The change is recorded as the agent's claim, in an event of its
// own. A lease that is not h's agent's gives ErrNoLease.
func (s *Service) Release(ctx context.Context, h Holder, id string, used Amounts, change Change) (Lease, error) {
	var out Lease
	_, err := s.logs.append(ctx, h.Customer, func(v *View) ([]eventlog.Event, error) {
		l, ok := v.Lease(id)
		if !ok || l.Agent != h.Agent {
			return nil, ErrNoLease
		}
		if !l.State.CanMoveTo(Released) {
			return nil, fmt.Errorf("%w: lease %s is %s", ErrMove, id, l.State)
		}
		now, actor := s.clock(), "agent:"+h.Agent
		events := []eventlog.Event{released(h.Customer, actor, id, ReasonReleased, used, now)}
		if change.Known() {
			events = append(events, changeClaimed(h.Customer, actor, id, change, v.overUsual(l, change), now))
		}
		return events, nil
	}, func(v *View) { out, _ = v.Lease(id) })
	if err != nil {
		return Lease{}, fmt.Errorf("lease: release: %w", err)
	}
	return out, nil
}

// Outcome records whether the step of h's own lease id did what it was for,
// Succeeded or Failed, as its agent says, while it is held or once it is
// released. A lease whose step never started, or that has an outcome, gives
// ErrMove; one that is not h's agent's, ErrNoLease.
func (s *Service) Outcome(ctx context.Context, h Holder, id, outcome string) (Lease, error) {
	return s.outcome(ctx, h.Customer, "agent:"+h.Agent, id, outcome, func(l Lease) bool { return h.Agent != "" && l.Agent == h.Agent })
}

// OutcomeOn records as Outcome does how the step of customer c's lease id
// went on machine, as the runner that ran it there saw it end. It takes the
// place of an outcome that the agent gave.
func (s *Service) OutcomeOn(ctx context.Context, c eventlog.CustomerID, runner, machine, id, outcome string) error {
	_, err := s.outcome(ctx, c, runnerActor+runner, id, outcome, func(l Lease) bool { return machine != "" && l.Machine == machine })
	return err
}

func (s *Service) outcome(ctx context.Context, c eventlog.CustomerID, actor, id, outcome string, theirs func(Lease) bool) (Lease, error) {
	if outcome != Succeeded && outcome != Failed {
		return Lease{}, fmt.Errorf("%w: outcome %q, want %s or %s", ErrInvalid, outcome, Succeeded, Failed)
	}
	var out Lease
	_, err := s.logs.append(ctx, c, func(v *View) ([]eventlog.Event, error) {
		l, ok := v.Lease(id)
		switch {
		case !ok || !theirs(l):
			return nil, ErrNoLease
		case !l.takesOutcome(actor):
			return nil, fmt.Errorf("%w: lease %s has its outcome, or its step never started", ErrMove, id)
		}
		return []eventlog.Event{outcomeOf(c, actor, id, outcome, s.clock())}, nil
	}, func(v *View) { out, _ = v.Lease(id) })
	if err != nil {
		return Lease{}, fmt.Errorf("lease: outcome: %w", err)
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

// StartOnRunner moves h's own granted lease id, which holds a machine, to
// running, by runner, the runner plugin that runs steps on that machine:
// its agent sent the step to the broker. It returns the lease and its
// cap, as StartOn does. A lease that is not h's agent's gives ErrNoLease;
// one that holds no machine, or is not granted, ErrMove.
func (s *Service) StartOnRunner(ctx context.Context, h Holder, runner, machine, id string) (Lease, Amounts, error) {
	var out Lease
	var limit Amounts
	_, err := s.logs.append(ctx, h.Customer, func(v *View) ([]eventlog.Event, error) {
		l, ok := v.Lease(id)
		switch {
		case !ok || h.Agent == "" || l.Agent != h.Agent:
			return nil, ErrNoLease
		case l.Machine == "":
			return nil, fmt.Errorf("%w: lease %s holds no machine", ErrMove, id)
		case l.Machine != machine:
			return nil, fmt.Errorf("%w: lease %s holds machine %s, not %s", ErrMove, id, l.Machine, machine)
		case l.State != Granted:
			return nil, fmt.Errorf("%w: lease %s is %s, not granted", ErrMove, id, l.State)
		}
		limit = Amounts{MemoryBytes: l.Room.MemoryBytes, DiskBytes: l.Room.DiskBytes}
		return []eventlog.Event{started(h.Customer, runnerActor+runner, id, s.clock())}, nil
	}, func(v *View) { out, _ = v.Lease(id) })
	if err != nil {
		return Lease{}, Amounts{}, fmt.Errorf("lease: start: %w", err)
	}
	return out, limit, nil
}
