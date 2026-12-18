package views

import (
	"context"
	"errors"
	"fmt"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
)

// appendTries is how many times Append decides and appends before it gives
// up on a log that another writer keeps moving.
const appendTries = 8

// Append is how state changes: it catches up with the log, asks decide for
// the next events given the view as of the log's head, and appends them
// right after that head, sealed in order, then applies them. When another
// writer appended first (eventlog.ErrConflict), it catches up and decides
// again, so the events always follow the state they were decided from; it
// gives up with the conflict after a few tries.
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
			continue
		case err != nil:
			return nil, fmt.Errorf("views: append to %q after seq %d: %w", r.customer, head.Seq, err)
		}
		return events, r.CatchUp(ctx)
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
