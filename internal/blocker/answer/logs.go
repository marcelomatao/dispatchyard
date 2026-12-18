package answer

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/marcelomatao/dispatchyard/internal/blocker"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/views"
)

// refusal is an error of a decision about the caller's request: nothing is
// recorded, and the view is sound.
type refusal struct{ error }

func (r refusal) Unwrap() error { return r.error }

// logs are the customers' views of one log, kept between calls.
type logs struct {
	store eventlog.Store

	mu         sync.Mutex
	byCustomer map[eventlog.CustomerID]*customerLog
}

// customerLog is one customer's view of the log.
type customerLog struct {
	mu sync.Mutex // held while the runner is used
	r  *views.Runner[*blocker.View]
}

func newLogs(store eventlog.Store) *logs {
	return &logs{store: store, byCustomer: make(map[eventlog.CustomerID]*customerLog)}
}

// use calls fn with c's runner, one call at a time per customer in this
// process. A runner stays stopped after an error, so after any error fn
// returns that is not a refusal the runner is dropped, and the next call
// starts a new one from the log.
func (l *logs) use(c eventlog.CustomerID, fn func(r *views.Runner[*blocker.View]) error) error {
	l.mu.Lock()
	cl, ok := l.byCustomer[c]
	if !ok {
		cl = &customerLog{}
		l.byCustomer[c] = cl
	}
	l.mu.Unlock()

	cl.mu.Lock()
	defer cl.mu.Unlock()
	if cl.r == nil {
		cl.r = views.New(l.store, c, blocker.NewView)
	}
	err := fn(cl.r)
	var ref refusal
	if errors.As(err, &ref) {
		return ref.error
	}
	if err != nil {
		cl.r = nil
	}
	return err
}

// append decides c's next events from its view and appends them.
func (l *logs) append(ctx context.Context, c eventlog.CustomerID, decide func(*blocker.View) ([]eventlog.Event, error)) error {
	return l.use(c, func(r *views.Runner[*blocker.View]) error {
		_, err := r.Append(ctx, decide)
		var ref refusal
		if err != nil && !errors.As(err, &ref) {
			return fmt.Errorf("answer: record: %w", err)
		}
		return err
	})
}

// event reads customer c's event at seq.
func (l *logs) event(ctx context.Context, c eventlog.CustomerID, seq uint64) (eventlog.Event, error) {
	events, err := l.store.Read(ctx, c, seq, 1)
	if err != nil {
		return eventlog.Event{}, fmt.Errorf("answer: read event %d: %w", seq, err)
	}
	if len(events) != 1 || events[0].Seq != seq {
		return eventlog.Event{}, fmt.Errorf("answer: event %d is not in the log", seq)
	}
	return events[0], nil
}
