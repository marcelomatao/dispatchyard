package mcptransport

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
)

// subscribeLimits bound one subscribe call, and the calls of one agent.
type subscribeLimits struct {
	// page is how many events one read of the log returns at most.
	page int
	// maxEvents is how many events one call delivers at most, and maxScan
	// how many it reads, delivered or not.
	maxEvents, maxScan int
	// maxOpen is how many subscribe calls one agent may have open at once.
	maxOpen int
	// wait is how long a call that has caught up waits for a new event.
	wait time.Duration
}

// errSubscription marks a subscribe call the broker refuses for what it
// asked; its message is for the agent.
var errSubscription = errors.New("subscribe")

func refusef(format string, args ...any) error {
	return fmt.Errorf("%w: %s", errSubscription, fmt.Sprintf(format, args...))
}

// subscription is one subscribe call.
type subscription struct {
	id     string
	caller Caller
	kinds  []string
	// after is the position to deliver the events after, or nil for the
	// customer's head when the call starts.
	after *uint64
}

// subscriber serves subscribe calls from a log: each call reads its
// caller's customer's log, and only that, after a position.
type subscriber struct {
	log    eventlog.Store
	limits subscribeLimits

	mu   sync.Mutex
	open map[Caller]int // the calls open per agent
}

func newSubscriber(log eventlog.Store, limits subscribeLimits) *subscriber {
	return &subscriber{log: log, limits: limits, open: make(map[Caller]int)}
}

// run delivers to send, in order, the events of sub's customer of sub's
// kinds after sub's position, and returns the position up to which it
// read: the one to resume after. It returns once it has delivered what
// was there, or after waiting up to its limit for a new event, or at
// its limits of events delivered or read. A refusal matches
// errSubscription; any other error is the broker's, or send's.
func (s *subscriber) run(ctx context.Context, sub subscription, send func(context.Context, delivered) error) (uint64, error) {
	kinds, err := checkKinds(sub.kinds)
	if err != nil {
		return 0, err
	}
	release, err := s.enter(sub.caller)
	if err != nil {
		return 0, err
	}
	defer release()
	// The customer is the checked caller's, and every read below names it,
	// so the store itself keeps the call to its log (on Postgres, under
	// row-level security too).
	customer := sub.caller.Customer
	head, err := s.log.Head(ctx, customer)
	if err != nil {
		return 0, fmt.Errorf("subscribe: head of %s: %w", customer, err)
	}
	pos := head.Seq
	if sub.after != nil {
		if *sub.after > head.Seq {
			return 0, refusef("position %d is past the end of this customer's log, at %d", *sub.after, head.Seq)
		}
		pos = *sub.after
	}
	waitCtx, cancel := context.WithTimeout(ctx, s.limits.wait)
	defer cancel()
	sent, read := 0, 0
	for {
		events, err := s.log.Read(ctx, customer, pos+1, s.limits.page)
		if err != nil {
			return pos, fmt.Errorf("subscribe: read %s after %d: %w", customer, pos, err)
		}
		for _, e := range events {
			if e.Customer != customer || e.Seq != pos+1 {
				return pos, fmt.Errorf("subscribe: the store answered a read of %s after %d with seq %d of %s",
					customer, pos, e.Seq, e.Customer)
			}
			pos, read = e.Seq, read+1
			if kind := kindOf(e.Type); slices.Contains(kinds, kind) {
				if err := send(ctx, deliveredOf(sub.id, kind, e)); err != nil {
					return pos, err
				}
				sent++
			}
			if sent >= s.limits.maxEvents || read >= s.limits.maxScan {
				return pos, nil
			}
		}
		if len(events) == s.limits.page {
			continue
		}
		if sent > 0 {
			return pos, nil
		}
		switch err := s.log.Wait(waitCtx, customer, pos); {
		case ctx.Err() != nil:
			return pos, ctx.Err()
		case errors.Is(err, context.DeadlineExceeded):
			return pos, nil
		case err != nil:
			return pos, fmt.Errorf("subscribe: wait on %s after %d: %w", customer, pos, err)
		}
	}
}

// checkKinds returns kinds checked to be one to three of the kinds the
// schema allows, without repeats.
func checkKinds(kinds []string) ([]string, error) {
	if len(kinds) == 0 {
		return nil, refusef("no kinds: name at least one of agent, blocker, answer")
	}
	if len(kinds) > len(kindPrefixes) {
		return nil, refusef("%d kinds: name at most %d", len(kinds), len(kindPrefixes))
	}
	out := make([]string, 0, len(kinds))
	for _, k := range kinds {
		if !slices.ContainsFunc(kindPrefixes, func(p struct{ kind, prefix string }) bool { return p.kind == k }) {
			// Checked against the schema already, so it is safe to echo.
			return nil, refusef("unknown kind %q: name agent, blocker or answer", k)
		}
		if !slices.Contains(out, k) {
			out = append(out, k)
		}
	}
	return out, nil
}

// enter counts a call of c's as open, and returns the function that ends
// it; it refuses the call when c has maxOpen open already.
func (s *subscriber) enter(c Caller) (func(), error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.open[c] >= s.limits.maxOpen {
		return nil, refusef("this agent has the most subscribe calls open that it may (%d): "+
			"end one first", s.limits.maxOpen)
	}
	s.open[c]++
	return func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.open[c]--; s.open[c] == 0 {
			delete(s.open, c)
		}
	}, nil
}
