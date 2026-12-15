package views

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
)

// Snapshot is a view's whole state at one point in a customer's log.
type Snapshot struct {
	Customer eventlog.CustomerID
	// Anchor is the last event applied to the view when it was taken.
	Anchor eventlog.Anchor
	// Format is the version of the view's snapshot encoding. A Runner uses a
	// snapshot only if its format is the one it was given.
	Format uint32
	// View is what View.Snapshot returned.
	View []byte
}

// SnapshotStore keeps the latest snapshot of each customer's view.
type SnapshotStore interface {
	// Put stores s as its customer's latest snapshot, replacing any before it.
	Put(ctx context.Context, s Snapshot) error
	// Get returns the customer's latest snapshot, or an error matching
	// ErrNoSnapshot when there is none.
	Get(ctx context.Context, customer eventlog.CustomerID) (Snapshot, error)
}

// ErrNoSnapshot is returned by SnapshotStore.Get for a customer with none.
var ErrNoSnapshot = errors.New("views: no snapshot")

// WithSnapshots turns snapshots on: the runner stores a snapshot in store after
// every `every` events it applies (checked after each page read), or only on
// demand when every is 0.
func WithSnapshots(store SnapshotStore, every uint64) Option {
	return func(o *options) { o.snapshots, o.every = store, every }
}

// WithSnapshotFormat sets the view's snapshot format version, recorded in each
// snapshot taken. The default is 1; change
// it whenever the view's Snapshot encoding changes.
func WithSnapshotFormat(v uint32) Option {
	return func(o *options) { o.format = v }
}

// TakeSnapshot stores a snapshot of the view as it is now. It may be called
// while Run follows the log, and after Run returns. It refuses a runner that
// has not built its view yet and one whose view refused an event.
func (r *Runner[V]) TakeSnapshot(ctx context.Context) error {
	if r.snapshots == nil {
		return errors.New("views: snapshots are off for this runner")
	}
	r.snapMu.Lock()
	defer r.snapMu.Unlock()
	r.mu.Lock()
	started, dirty, anchor := r.started, r.dirty, r.anchor
	var b []byte
	var err error
	if started && !dirty {
		b, err = r.view.Snapshot()
	}
	r.mu.Unlock()
	switch {
	case !started:
		return errors.New("views: no snapshot before the view is built")
	case dirty:
		return errors.New("views: no snapshot of a view that refused an event")
	case err != nil:
		return fmt.Errorf("views: snapshot %q at seq %d: %w", r.customer, anchor.Seq, err)
	}
	s := Snapshot{Customer: r.customer, Anchor: anchor, Format: r.format, View: b}
	if err := r.snapshots.Put(ctx, s); err != nil {
		return fmt.Errorf("views: store snapshot of %q at seq %d: %w", r.customer, anchor.Seq, err)
	}
	r.snapSeq = anchor.Seq
	return nil
}

// snapshotIfDue takes a snapshot when `every` events were applied since the last.
func (r *Runner[V]) snapshotIfDue(ctx context.Context) error {
	if r.snapshots == nil || r.every == 0 {
		return nil
	}
	r.snapMu.Lock()
	due := r.Anchor().Seq >= r.snapSeq+r.every
	r.snapMu.Unlock()
	if !due {
		return nil
	}
	return r.TakeSnapshot(ctx)
}

// MemorySnapshots is a SnapshotStore in memory. It is safe for concurrent use.
type MemorySnapshots struct {
	mu    sync.Mutex
	snaps map[eventlog.CustomerID]Snapshot
}

var _ SnapshotStore = (*MemorySnapshots)(nil)

// NewMemorySnapshots returns an empty MemorySnapshots.
func NewMemorySnapshots() *MemorySnapshots {
	return &MemorySnapshots{snaps: make(map[eventlog.CustomerID]Snapshot)}
}

// Put stores a copy of s.
func (m *MemorySnapshots) Put(_ context.Context, s Snapshot) error {
	s.View = bytes.Clone(s.View)
	m.mu.Lock()
	defer m.mu.Unlock()
	m.snaps[s.Customer] = s
	return nil
}

// Get returns a copy of the customer's latest snapshot.
func (m *MemorySnapshots) Get(_ context.Context, customer eventlog.CustomerID) (Snapshot, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, ok := m.snaps[customer]
	if !ok {
		return Snapshot{}, fmt.Errorf("%w for %q", ErrNoSnapshot, customer)
	}
	s.View = bytes.Clone(s.View)
	return s, nil
}
