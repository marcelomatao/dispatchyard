// Package views builds a customer's current state from the event log and keeps
// it current. A View holds the state and changes only when it is given an
// event; a Runner feeds it every event of one customer, in order, after
// checking the hash chain. The package knows no domain and no transport: the
// board, queues and quotas are Views defined elsewhere.
package views

import (
	"context"
	"fmt"
	"sync"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
)

// View is one customer's state, built only from that customer's events.
//
// Apply must be deterministic: the same events in the same order always give
// the same state, so it must not read the clock, the environment or anything
// outside the event. Snapshot and Restore save and load the whole state, so a
// restart need not replay the log from its first event.
type View interface {
	// Apply changes the state by one event. An error stops the Runner.
	Apply(e eventlog.Event) error
	// Snapshot returns the whole state as bytes that Restore accepts.
	Snapshot() ([]byte, error)
	// Restore replaces the state with one returned by Snapshot.
	Restore(b []byte) error
}

// DefaultPageSize is how many events a Runner reads from the store at a time.
const DefaultPageSize = 500

// Runner builds one customer's view from a Store and keeps it current.
//
// CatchUp and Run feed the view and must not be called concurrently with each
// other. Read, Anchor and WaitApplied are safe to call from any goroutine at
// any time. After any error the Runner stays stopped and returns that error
// again; make a new one to start over. The one exception is a CatchUp whose
// context ended: the Runner keeps what it applied, and the next CatchUp goes
// on from there.
type Runner[V View] struct {
	store     eventlog.Store
	customer  eventlog.CustomerID
	newView   func() V
	pageSize  int
	snapshots SnapshotStore // nil when snapshots are off
	every     uint64        // events between automatic snapshots; 0 for none
	format    uint32

	mu      sync.Mutex // guards the fields below it
	view    V
	anchor  eventlog.Anchor
	started bool          // the snapshot, if any, has been looked at
	dirty   bool          // Apply failed, so the view may be part way through an event
	skipped error         // why the snapshot was not used at start
	err     error         // why the runner stopped, once it has
	notify  chan struct{} // closed and replaced when anchor moves or the runner stops

	snapMu  sync.Mutex // held while a snapshot is taken and stored, so they stay in order
	snapSeq uint64     // seq of the last snapshot stored or restored
}

// Option sets an optional Runner setting.
type Option func(*options)

type options struct {
	pageSize  int
	snapshots SnapshotStore
	every     uint64
	format    uint32
}

// WithPageSize sets how many events are read from the store at a time. A size
// below 1 keeps DefaultPageSize.
func WithPageSize(n int) Option {
	return func(o *options) {
		if n > 0 {
			o.pageSize = n
		}
	}
}

// New returns a Runner for customer's events in store, feeding a view made by
// newView. It reads nothing until CatchUp or Run.
func New[V View](store eventlog.Store, customer eventlog.CustomerID, newView func() V, opts ...Option) *Runner[V] {
	o := options{pageSize: DefaultPageSize, format: 1}
	for _, opt := range opts {
		opt(&o)
	}
	return &Runner[V]{
		store:     store,
		customer:  customer,
		newView:   newView,
		pageSize:  o.pageSize,
		snapshots: o.snapshots,
		every:     o.every,
		format:    o.format,
		view:      newView(),
		notify:    make(chan struct{}),
	}
}

// Anchor returns the sequence number and hash of the last event applied, or
// the zero Anchor before any.
func (r *Runner[V]) Anchor() eventlog.Anchor {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.anchor
}

// Read calls fn with the view and the anchor of the last event applied to it,
// while no event is being applied. fn must not keep the view or change it, and
// must not call the Runner's other methods.
func (r *Runner[V]) Read(fn func(view V, anchor eventlog.Anchor)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	fn(r.view, r.anchor)
}

// CatchUp applies every event the store holds after the last one applied, page
// by page, checking each page's hash chain before applying any of it. It
// returns when it has applied the last event the store returned. A broken chain
// stops it with an error that wraps the *eventlog.ChainError.
//
// The first call starts from the latest snapshot when one is usable (see
// SnapshotSkipped), and from the log's first event otherwise. With automatic
// snapshots on, a snapshot is taken after each page that reaches the interval;
// failing to store it stops the runner.
func (r *Runner[V]) CatchUp(ctx context.Context) error {
	r.mu.Lock()
	err, started := r.err, r.started
	r.mu.Unlock()
	if err != nil {
		return err
	}
	if !started {
		if err := r.restore(ctx); err != nil {
			return r.stopUnlessEnded(ctx, err)
		}
	}
	for {
		from := r.Anchor().Seq + 1
		page, err := r.store.Read(ctx, r.customer, from, r.pageSize)
		if err != nil {
			return r.stopUnlessEnded(ctx, fmt.Errorf("views: read %q from seq %d: %w", r.customer, from, err))
		}
		if len(page) == 0 {
			return nil
		}
		if err := r.apply(page); err != nil {
			return r.stop(err)
		}
		if err := r.snapshotIfDue(ctx); err != nil {
			return r.stopUnlessEnded(ctx, err)
		}
		if len(page) < r.pageSize {
			return nil
		}
	}
}

// apply checks that page continues the chain from the anchor and applies it.
func (r *Runner[V]) apply(page []eventlog.Event) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if page[0].Customer != r.customer {
		return fmt.Errorf("views: %q: %w", r.customer, &eventlog.ChainError{
			Seq:    r.anchor.Seq + 1,
			Reason: fmt.Sprintf("customer %q in the log of %q", page[0].Customer, r.customer),
		})
	}
	if err := eventlog.VerifyChain(r.anchor, page); err != nil {
		return fmt.Errorf("views: %q: %w", r.customer, err)
	}
	defer r.wake()
	for _, e := range page {
		if err := r.view.Apply(e); err != nil {
			r.dirty = true
			return fmt.Errorf("views: %q: apply seq %d (%s): %w", r.customer, e.Seq, e.Type, err)
		}
		r.anchor = e.Anchor()
	}
	return nil
}

// stop records err as the reason the runner stopped, unless it already has
// one, and returns the reason.
func (r *Runner[V]) stop(err error) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.err == nil {
		r.err = err
		r.wake()
	}
	return r.err
}

// stopUnlessEnded returns err, and stops the runner for it unless ctx ended:
// then nothing is wrong with the view, which holds every page read so far.
func (r *Runner[V]) stopUnlessEnded(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return err
	}
	return r.stop(err)
}

// Err returns why the runner stopped, or nil while it can go on.
func (r *Runner[V]) Err() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.err
}

// wake tells waiters that the anchor moved or the runner stopped. r.mu is held.
func (r *Runner[V]) wake() {
	close(r.notify)
	r.notify = make(chan struct{})
}
