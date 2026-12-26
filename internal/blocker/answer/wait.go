package answer

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/blocker"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/views"
)

// Standing is where a blocker stands for the agent waiting on it.
type Standing uint8

// The standings, as the wait_for_answer tool's state names them.
const (
	Pending  Standing = iota + 1 // no answer yet
	Answered                     // its answer is recorded
	Expired                      // its deadline passed with no answer
)

var standingNames = [...]string{Pending: "pending", Answered: "answered", Expired: "expired"}

// String returns the standing's name in the tool's schema, or "" for none.
func (s Standing) String() string {
	if s < Pending || s > Expired {
		return ""
	}
	return standingNames[s]
}

// State is where a blocker stands for the agent that raised it: the blocker
// as the broker recorded it, masked, which its answer's fingerprint covers,
// and, once Answered, the signed answer.
type State struct {
	Blocker  blocker.Blocker
	Standing Standing
	Answer   Answer
}

// Wait returns where blocker id stands for c, the agent that raised it.
// While the blocker has no answer and its deadline has not come, it waits
// up to d for one; it returns Pending when d runs out first.
//
// Every call after the answer is recorded returns that same signed answer,
// byte for byte, until a person reverses it, and then the person's: an agent
// that lost its connection, or the result, calls again and gets it again. It
// refuses a blocker the customer's log does not hold and one another agent
// raised alike (ErrNoBlocker), and returns ctx's error when ctx ends first.
func (s *Service) Wait(ctx context.Context, c blocker.Caller, id string, d time.Duration) (State, error) {
	waitCtx, cancel := context.WithTimeout(ctx, d)
	defer cancel()
	for {
		if err := ctx.Err(); err != nil {
			return State{}, err
		}
		st, head, err := s.status(ctx, c, id)
		if err != nil {
			return State{}, err
		}
		now := s.clock()
		switch {
		case st.AnswerSeq != 0:
			return s.state(ctx, c.Customer, st, Answered)
		case !st.Deadline.IsZero() && !now.Before(st.Deadline):
			return s.state(ctx, c.Customer, st, Expired)
		case waitCtx.Err() != nil:
			return s.state(ctx, c.Customer, st, Pending)
		}
		if err := s.waitAfter(waitCtx, c.Customer, head.Seq, st.Deadline.Sub(now), !st.Deadline.IsZero()); err != nil {
			return State{}, err
		}
	}
}

// waitAfter waits for an event of customer c after seq, for no longer than
// until, when bounded. Running out of time is no error: the caller looks
// again.
func (s *Service) waitAfter(ctx context.Context, c eventlog.CustomerID, seq uint64, until time.Duration, bounded bool) error {
	if bounded {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, until)
		defer cancel()
	}
	err := s.logs.store.Wait(ctx, c, seq)
	if err != nil && !errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("answer: wait on %s after %d: %w", c, seq, err)
	}
	return nil
}

// status returns what c's customer's view, caught up with the log, knows
// of blocker id, and the view's anchor.
func (s *Service) status(ctx context.Context, c blocker.Caller, id string) (blocker.Status, eventlog.Anchor, error) {
	var (
		st   blocker.Status
		head eventlog.Anchor
		ok   bool
	)
	err := s.logs.use(c.Customer, func(r *views.Runner[*blocker.View]) error {
		if err := r.CatchUp(ctx); err != nil {
			return fmt.Errorf("answer: read the log: %w", err)
		}
		r.Read(func(v *blocker.View, a eventlog.Anchor) { st, ok = v.Blocker(id); head = a })
		return nil
	})
	switch {
	case err != nil:
		return blocker.Status{}, eventlog.Anchor{}, err
	case !ok || st.Agent != c.Agent:
		return blocker.Status{}, eventlog.Anchor{}, ErrNoBlocker
	}
	return st, head, nil
}

// state opens the blocker st describes, and its answer when it has one.
func (s *Service) state(ctx context.Context, c eventlog.CustomerID, st blocker.Status, standing Standing) (State, error) {
	b, err := s.openBlocker(ctx, c, st.Seq)
	if err != nil {
		return State{}, err
	}
	out := State{Blocker: b, Standing: standing}
	if standing != Answered {
		return out, nil
	}
	e, err := s.logs.event(ctx, c, st.AnswerSeq)
	if err != nil {
		return State{}, err
	}
	rec, err := Open(ctx, s.keys, c, e)
	if err != nil {
		return State{}, err
	}
	out.Answer = rec.Answer
	return out, nil
}
