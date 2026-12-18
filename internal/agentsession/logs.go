package agentsession

import (
	"context"
	"sync"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/views"
)

// logs keeps one view of the sessions per customer, each behind its own
// lock, so a change is decided from and appended to its customer's log
// alone, one at a time within this process. Other processes on the same
// log are kept in order by views.Runner.Append.
type logs struct {
	store eventlog.Store

	mu         sync.Mutex
	byCustomer map[eventlog.CustomerID]*customerLog
}

type customerLog struct {
	mu sync.Mutex // held while the runner is used
	r  *views.Runner[*View]
}

func newLogs(store eventlog.Store) *logs {
	return &logs{store: store, byCustomer: make(map[eventlog.CustomerID]*customerLog)}
}

// with calls fn with c's runner, under its lock. When fn fails, the runner
// may have stopped (a runner stays stopped after any error, a cancelled
// context included), so it is dropped and the next call starts a new one
// from the log.
func (l *logs) with(c eventlog.CustomerID, fn func(r *views.Runner[*View]) error) error {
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
		cl.r = views.New(l.store, c, NewView)
	}
	err := fn(cl.r)
	if err != nil {
		cl.r = nil
	}
	return err
}

// append decides c's next events from its view and appends them (see
// views.Runner.Append), then calls after with the view that holds them.
func (l *logs) append(ctx context.Context, c eventlog.CustomerID, decide func(*View) ([]eventlog.Event, error),
	after func(*View)) error {
	return l.with(c, func(r *views.Runner[*View]) error {
		if _, err := r.Append(ctx, decide); err != nil {
			return err
		}
		r.Read(func(v *View, _ eventlog.Anchor) { after(v) })
		return nil
	})
}

// read catches c's view up with the log and calls fn with it.
func (l *logs) read(ctx context.Context, c eventlog.CustomerID, fn func(*View)) error {
	return l.with(c, func(r *views.Runner[*View]) error {
		if err := r.CatchUp(ctx); err != nil {
			return err
		}
		r.Read(func(v *View, _ eventlog.Anchor) { fn(v) })
		return nil
	})
}
