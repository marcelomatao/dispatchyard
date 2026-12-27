package checkpoint

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
)

// Policy says when a checkpoint of a customer's log is due: when the log has
// events and no checkpoint yet, and after that once the log has moved on and
// either trigger fires.
type Policy struct {
	// Every is the number of events since the latest checkpoint that makes a
	// new one due. Zero turns the count trigger off.
	Every uint64
	// Interval is the time since the latest checkpoint that makes a new one
	// due. Zero turns the time trigger off.
	Interval time.Duration
}

// Validate checks that at least one trigger is on and the interval is not negative.
func (p Policy) Validate() error {
	if p.Interval < 0 {
		return fmt.Errorf("%w: checkpoint interval %v is negative", ErrInvalid, p.Interval)
	}
	if p.Every == 0 && p.Interval == 0 {
		return fmt.Errorf("%w: checkpoint policy has neither a count nor an interval", ErrInvalid)
	}
	return nil
}

// Due reports whether a checkpoint of a log whose head is head is due at now.
// latest is the customer's latest checkpoint, if hasLatest.
func (p Policy) Due(head eventlog.Anchor, latest Checkpoint, hasLatest bool, now time.Time) bool {
	switch {
	case head.Seq == 0:
		return false
	case !hasLatest:
		return true
	case head.Seq <= latest.Anchor.Seq:
		return false
	case p.Every > 0 && head.Seq-latest.Anchor.Seq >= p.Every:
		return true
	default:
		return p.Interval > 0 && now.Sub(latest.Time) >= p.Interval
	}
}

// Checkpointer takes a customer's checkpoints as its Policy says, signed by
// its Signer and timed by its clock.
type Checkpointer struct {
	log    eventlog.Store
	store  Store
	signer *Signer
	policy Policy
	now    func() time.Time
}

// NewCheckpointer returns a Checkpointer for the given log and checkpoint
// store. now is the clock it reads the checkpoint time from.
func NewCheckpointer(log eventlog.Store, store Store, signer *Signer, p Policy, now func() time.Time) (*Checkpointer, error) {
	if err := p.Validate(); err != nil {
		return nil, err
	}
	if log == nil || store == nil || signer == nil || now == nil {
		return nil, fmt.Errorf("%w: checkpointer needs a log, a store, a signer and a clock", ErrInvalid)
	}
	return &Checkpointer{log: log, store: store, signer: signer, policy: p, now: now}, nil
}

// Tick takes a checkpoint of customer's log head if one is due, and returns it
// with true. Before signing it checks that the events since the latest
// checkpoint chain on from it, so a checkpoint never blesses a log that was
// rewritten behind the previous one; the error then wraps eventlog.ErrBrokenChain,
// or ErrTruncated for a log that ends before its latest checkpoint, due or not.
func (c *Checkpointer) Tick(ctx context.Context, customer eventlog.CustomerID) (Checkpoint, bool, error) {
	return c.take(ctx, customer, c.policy.Due)
}

// Flush takes a checkpoint of customer's log head whenever the log has moved
// on since its latest checkpoint, whatever the policy says, and returns it
// with true; for a clean stop, so the last events are covered too. It checks
// the chain as Tick does.
func (c *Checkpointer) Flush(ctx context.Context, customer eventlog.CustomerID) (Checkpoint, bool, error) {
	return c.take(ctx, customer, func(head eventlog.Anchor, latest Checkpoint, hasLatest bool, _ time.Time) bool {
		return head.Seq > 0 && (!hasLatest || head.Seq > latest.Anchor.Seq)
	})
}

// take takes a checkpoint of customer's log head when due says one is due.
func (c *Checkpointer) take(ctx context.Context, customer eventlog.CustomerID,
	due func(head eventlog.Anchor, latest Checkpoint, hasLatest bool, now time.Time) bool,
) (Checkpoint, bool, error) {
	// In this order: a log only grows, so its head is not before a checkpoint
	// that was there already.
	latest, hasLatest, err := c.store.Latest(ctx, customer)
	if err != nil {
		return Checkpoint{}, false, fmt.Errorf("checkpoint: read latest checkpoint: %w", err)
	}
	head, err := c.log.Head(ctx, customer)
	if err != nil {
		return Checkpoint{}, false, fmt.Errorf("checkpoint: read log head: %w", err)
	}
	if hasLatest && head.Seq < latest.Anchor.Seq {
		return Checkpoint{}, false, newError(ErrTruncated, latest, "the log ends at seq %d", head.Seq)
	}
	now := c.now()
	if !due(head, latest, hasLatest, now) {
		return Checkpoint{}, false, nil
	}
	prev := latest.Anchor // the zero Anchor when there is no checkpoint yet
	err = readEvents(ctx, c.log, customer, prev.Seq, head.Seq, func(events []eventlog.Event) error {
		if err := eventlog.VerifyChain(prev, events); err != nil {
			return err
		}
		prev = events[len(events)-1].Anchor()
		return nil
	})
	if err == nil && prev != head {
		err = fmt.Errorf("%w: log reads up to seq %d, head is seq %d", eventlog.ErrBrokenChain, prev.Seq, head.Seq)
	}
	if err != nil {
		return Checkpoint{}, false, fmt.Errorf("checkpoint: %s: %w", customer, err)
	}
	cp, err := c.signer.Sign(customer, head, now)
	if err != nil {
		return Checkpoint{}, false, err
	}
	if err := c.store.Append(ctx, cp); err != nil {
		return Checkpoint{}, false, fmt.Errorf("checkpoint: store checkpoint: %w", err)
	}
	return cp, true, nil
}

// readPageSize is how many events one Read asks for.
const readPageSize = 512

// readEvents calls fn with customer's events after seq after, in pages, up to
// and including seq upTo, or to the end of the log when upTo is 0.
func readEvents(ctx context.Context, log eventlog.Store, customer eventlog.CustomerID, after, upTo uint64,
	fn func([]eventlog.Event) error) error {
	for upTo == 0 || after < upTo {
		page, err := log.Read(ctx, customer, after+1, readPageSize)
		if err != nil {
			return fmt.Errorf("read log from seq %d: %w", after+1, err)
		}
		for upTo != 0 && len(page) > 0 && page[len(page)-1].Seq > upTo {
			page = page[:len(page)-1]
		}
		if len(page) == 0 {
			return nil
		}
		if err := fn(page); err != nil {
			return err
		}
		if page[len(page)-1].Seq <= after {
			return errors.New("log read went backwards")
		}
		after = page[len(page)-1].Seq
	}
	return nil
}
