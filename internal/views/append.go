package views

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
)

// appendTries is how many times Append decides and appends before it gives
// up on a log that another writer keeps moving.
const appendTries = 20

// The third try waits up to pauseFirst, and each later one up to twice as long
// as the one before it, but no more than pauseMost. Writers that waited no
// time, or the same, would keep meeting each other on a busy log.
const (
	pauseFirst = 5 * time.Millisecond
	pauseMost  = 100 * time.Millisecond
)

// Append is how state changes: it catches up with the log, asks decide for
// the next events given the view as of the log's head, and appends them
// right after that head, sealed in order, then applies them. When another
// writer appended first (eventlog.ErrConflict), it catches up and decides
// again, so the events always follow the state they were decided from; from the
// third try on it waits a little first, and it gives up with the conflict after
// a few tries.
//
// decide returns the events unsealed: Seq, PrevHash and Hash are Append's
// to set, and an empty Customer is set to the runner's. It may return no
// events, and then nothing is appended. It must not keep the view, change
// it or call the Runner's methods. An error from decide is returned as it
// is, and nothing is appended.
//
// Append returns the events as stored. If they are stored but applying
// them fails, it returns them with the error that stopped the runner. Like
// CatchUp, it must not be called concurrently with CatchUp, Run or another
// Append.
func (r *Runner[V]) Append(ctx context.Context, decide func(view V) ([]eventlog.Event, error)) ([]eventlog.Event, error) {
	for try := 1; ; try++ {
		if err := r.CatchUp(ctx); err != nil {
			return nil, err
		}
		var (
			events []eventlog.Event
			head   eventlog.Anchor
			err    error
		)
		r.Read(func(v V, a eventlog.Anchor) {
			head = a
			events, err = decide(v)
		})
		if err != nil || len(events) == 0 {
			return nil, err
		}
		if events, err = r.seal(head, events); err != nil {
			return nil, err
		}
		err = r.store.Append(ctx, head, events)
		switch {
		case errors.Is(err, eventlog.ErrConflict) && try < appendTries:
			if !pause(ctx, try) {
				return nil, fmt.Errorf("views: append to %q after seq %d: %w", r.customer, head.Seq, ctx.Err())
			}
			continue
		case err != nil:
			return nil, fmt.Errorf("views: append to %q after seq %d: %w", r.customer, head.Seq, err)
		}
		return events, r.CatchUp(ctx)
	}
}

// pause waits a random time before the try after try, and reports whether ctx still holds.
func pause(ctx context.Context, try int) bool {
	if try < 2 {
		return ctx.Err() == nil
	}
	t := time.NewTimer(rand.N(min(pauseFirst<<(try-2), pauseMost))) //nolint:gosec // no secret
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// seal returns a copy of events, checked and chained after head.
func (r *Runner[V]) seal(head eventlog.Anchor, events []eventlog.Event) ([]eventlog.Event, error) {
	out := make([]eventlog.Event, len(events))
	for i, e := range events {
		if e.Customer == "" {
			e.Customer = r.customer
		}
		if e.Customer != r.customer {
			return nil, fmt.Errorf("%w: event %d is for %q, not %q", eventlog.ErrInvalid, i, e.Customer, r.customer)
		}
		if err := e.Validate(); err != nil {
			return nil, fmt.Errorf("event %d: %w", i, err)
		}
		out[i] = e.Seal(head)
		head = out[i].Anchor()
	}
	return out, nil
}
