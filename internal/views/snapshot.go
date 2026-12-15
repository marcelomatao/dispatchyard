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
