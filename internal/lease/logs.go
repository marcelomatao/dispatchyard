package lease

import (
	"context"
	"errors"
	"sync"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/views"
)

// logs keeps one view of the leases per customer, each behind its own
// lock, so a move is decided from and appended to its customer's log
// alone, one at a time within this process. Other processes on the same
// log are kept in order by views.Runner.Append.
type logs struct {
	store   eventlog.Store
	newView func() *View

	mu         sync.Mutex
	byCustomer map[eventlog.CustomerID]*customerLog
}

type customerLog struct {
	mu sync.Mutex // held while the runner is used
	r  *views.Runner[*View]
}

func newLogs(store eventlog.Store, newView func() *View) *logs {
	return &logs{store: store, newView: newView, byCustomer: make(map[eventlog.CustomerID]*customerLog)}
}

// refusal is a decision's own error: the view is sound, so the runner is
// kept.
type refusal struct{ error }

func (r refusal) Unwrap() error { return r.error }

// with calls fn with c's runner, under its lock. When fn fails other than
// by a refusal, the runner may have stopped, so it is dropped and the next
// call starts a new one from the log. One that ctx's end cut short did not
// stop, and the next call goes on with it.
func (l *logs) with(ctx context.Context, c eventlog.CustomerID, fn func(r *views.Runner[*View]) error) error {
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
		cl.r = views.New(l.store, c, l.newView)
	}
	err := fn(cl.r)
	var ref refusal
	if errors.As(err, &ref) {
		return ref.error
	}
	if err != nil && (ctx.Err() == nil || cl.r.Err() != nil) {
		cl.r = nil
	}
	return err
}

// append decides c's next events from its view and appends them, then
// calls after with the view that holds them. It returns the events
// appended.
func (l *logs) append(ctx context.Context, c eventlog.CustomerID, decide func(*View) ([]eventlog.Event, error),
	after func(*View)) ([]eventlog.Event, error) {
	var appended []eventlog.Event
	err := l.with(ctx, c, func(r *views.Runner[*View]) error {
		events, err := r.Append(ctx, func(v *View) ([]eventlog.Event, error) {
			events, err := decide(v)
			if err != nil {
				return nil, refusal{err}
			}
			return events, nil
		})
		if err != nil {
			return err
		}
		appended = events
		r.Read(func(v *View, _ eventlog.Anchor) { after(v) })
		return nil
	})
	return appended, err
}

// read catches c's view up with the log and calls fn with it.
func (l *logs) read(ctx context.Context, c eventlog.CustomerID, fn func(*View)) error {
	return l.with(ctx, c, func(r *views.Runner[*View]) error {
		if err := r.CatchUp(ctx); err != nil {
			return err
		}
		r.Read(func(v *View, _ eventlog.Anchor) { fn(v) })
		return nil
	})
}
