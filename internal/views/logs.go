package views

import (
	"context"
	"errors"
	"sync"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
)

// Logs keeps one view per customer of one store, each behind its own lock,
// so a change is decided from and appended to its customer's log alone, one
// at a time within this process. Other processes on the same log are kept in
// order by Runner.Append. It is safe for concurrent use.
type Logs[V View] struct {
	store   eventlog.Store
	newView func() V

	mu         sync.Mutex
	byCustomer map[eventlog.CustomerID]*customerLog[V]
}

type customerLog[V View] struct {
	mu sync.Mutex // held while the runner is used
	r  *Runner[V]
}

// NewLogs returns the views newView makes of store's customers.
func NewLogs[V View](store eventlog.Store, newView func() V) *Logs[V] {
	return &Logs[V]{store: store, newView: newView, byCustomer: make(map[eventlog.CustomerID]*customerLog[V])}
}

// Refusal marks err as a decision's own, about the caller's request: the
// view is sound, so it is kept, and Append and Read return err as it is.
func Refusal(err error) error { return refusal{err} }

type refusal struct{ error }

func (r refusal) Unwrap() error { return r.error }

// Read catches c's view up with the log and calls fn with it. fn must not
// keep the view or change it.
func (l *Logs[V]) Read(ctx context.Context, c eventlog.CustomerID, fn func(V) error) error {
	return l.with(ctx, c, func(r *Runner[V]) error {
		if err := r.CatchUp(ctx); err != nil {
			return err
		}
		var err error
		r.Read(func(v V, _ eventlog.Anchor) { err = fn(v) })
		return err
	})
}

// Append decides c's next events from its view and appends them, as
// Runner.Append does.
func (l *Logs[V]) Append(ctx context.Context, c eventlog.CustomerID, decide func(V) ([]eventlog.Event, error)) error {
	return l.with(ctx, c, func(r *Runner[V]) error {
		_, err := r.Append(ctx, decide)
		return err
	})
}

// with calls fn with c's runner, under its lock. A runner stays stopped
// after any error, so one that failed other than by a Refusal is dropped,
// and the next call starts a new one from the log. One that ctx's end cut
// short did not stop, and the next call goes on with it.
func (l *Logs[V]) with(ctx context.Context, c eventlog.CustomerID, fn func(*Runner[V]) error) error {
	l.mu.Lock()
	cl, ok := l.byCustomer[c]
	if !ok {
		cl = &customerLog[V]{}
		l.byCustomer[c] = cl
	}
	l.mu.Unlock()

	cl.mu.Lock()
	defer cl.mu.Unlock()
	if cl.r == nil {
		cl.r = New(l.store, c, l.newView)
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
