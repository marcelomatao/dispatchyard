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

var (
	// ErrNoSnapshot is returned by SnapshotStore.Get for a customer with none.
	ErrNoSnapshot = errors.New("views: no snapshot")
	// ErrSnapshotUnusable is wrapped by the error SnapshotSkipped returns when a
	// snapshot was found but the view was rebuilt from the log's start instead.
	ErrSnapshotUnusable = errors.New("views: snapshot not used")
)

// WithSnapshots turns snapshots on: the runner starts from the latest usable
// snapshot in store, and takes a new one after every `every` events it applies
// (checked after each page read), or only on demand when every is 0.
func WithSnapshots(store SnapshotStore, every uint64) Option {
	return func(o *options) { o.snapshots, o.every = store, every }
}

// WithSnapshotFormat sets the view's snapshot format version, recorded in each
// snapshot taken and required of each snapshot used. The default is 1; change
// it whenever the view's Snapshot encoding changes.
func WithSnapshotFormat(v uint32) Option {
	return func(o *options) { o.format = v }
}

// SnapshotSkipped returns why a snapshot found at start was not used, wrapping
// ErrSnapshotUnusable, or nil when one was used, none was found or the runner
// has not started.
func (r *Runner[V]) SnapshotSkipped() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.skipped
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

// restore starts the view from the latest snapshot if it is usable, and marks
// the runner started. A snapshot that is not usable is recorded and skipped.
func (r *Runner[V]) restore(ctx context.Context) error {
	snap, view, err := r.loadSnapshot(ctx)
	var skipped error
	if errors.Is(err, ErrSnapshotUnusable) {
		skipped, err = err, nil
	}
	if err != nil {
		return err
	}
	r.snapMu.Lock()
	defer r.snapMu.Unlock()
	r.mu.Lock()
	defer r.mu.Unlock()
	r.started, r.skipped = true, skipped
	if snap != nil {
		r.view, r.anchor, r.snapSeq = view, snap.Anchor, snap.Anchor.Seq
		r.wake()
	}
	return nil
}

// loadSnapshot returns the latest snapshot and a view restored from it, nil
// when there is none, or an error wrapping ErrSnapshotUnusable that says why
// it does not fit. Any other error is the context's end or a failed log read.
func (r *Runner[V]) loadSnapshot(ctx context.Context) (*Snapshot, V, error) {
	var view V
	if r.snapshots == nil {
		return nil, view, nil
	}
	snap, err := r.snapshots.Get(ctx, r.customer)
	switch {
	case errors.Is(err, ErrNoSnapshot):
		return nil, view, nil
	case ctx.Err() != nil:
		return nil, view, ctx.Err()
	case err != nil:
		return nil, view, fmt.Errorf("%w: %w", ErrSnapshotUnusable, err)
	}
	if err := r.checkSnapshot(ctx, snap); err != nil {
		return nil, view, err
	}
	view = r.newView()
	if err := view.Restore(snap.View); err != nil {
		return nil, view, fmt.Errorf("%w: restore at seq %d: %w", ErrSnapshotUnusable, snap.Anchor.Seq, err)
	}
	return &snap, view, nil
}

// checkSnapshot returns an error wrapping ErrSnapshotUnusable when snap does
// not fit this runner, or its anchor is not the event at that seq in the log.
func (r *Runner[V]) checkSnapshot(ctx context.Context, snap Snapshot) error {
	unusable := func(reason string, args ...any) error {
		return fmt.Errorf("%w: snapshot of %q at seq %d: %s", ErrSnapshotUnusable,
			snap.Customer, snap.Anchor.Seq, fmt.Sprintf(reason, args...))
	}
	switch {
	case snap.Customer != r.customer:
		return unusable("taken for another customer")
	case snap.Format != r.format:
		return unusable("format %d, want %d", snap.Format, r.format)
	case snap.Anchor.Seq == 0 && snap.Anchor.Hash != eventlog.Hash{}:
		return unusable("seq 0 with a hash")
	case snap.Anchor.Seq == 0:
		return nil
	}
	events, err := r.store.Read(ctx, r.customer, snap.Anchor.Seq, 1)
	switch {
	case err != nil:
		return fmt.Errorf("views: read %q at snapshot seq %d: %w", r.customer, snap.Anchor.Seq, err)
	case len(events) == 0 || events[0].Seq != snap.Anchor.Seq:
		return unusable("the log has no event at that seq")
	case events[0].Hash != snap.Anchor.Hash:
		return unusable("the event at that seq has another hash")
	}
	return nil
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
