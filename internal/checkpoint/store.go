package checkpoint

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
)

// ErrStale is returned by Store.Append for a checkpoint whose seq is not after
// the customer's latest checkpoint.
var ErrStale = errors.New("checkpoint: not after the latest checkpoint")

// Store keeps each customer's checkpoints, append-only, in seq order. It does
// not check signatures; Verify does.
type Store interface {
	// Append adds a checkpoint. Its seq must be after the customer's latest
	// checkpoint, or Append returns ErrStale.
	Append(ctx context.Context, c Checkpoint) error
	// List returns the customer's checkpoints in seq order.
	List(ctx context.Context, customer eventlog.CustomerID) ([]Checkpoint, error)
	// Latest returns the customer's checkpoint with the highest seq, and false
	// when there is none.
	Latest(ctx context.Context, customer eventlog.CustomerID) (Checkpoint, bool, error)
}

// MemoryStore is an in-memory Store, for tests. The zero value is not usable;
// use NewMemoryStore.
type MemoryStore struct {
	mu   sync.Mutex
	byID map[eventlog.CustomerID][]Checkpoint
}

var _ Store = (*MemoryStore)(nil)

// NewMemoryStore returns an empty store.
func NewMemoryStore() *MemoryStore {
	return &MemoryStore{byID: make(map[eventlog.CustomerID][]Checkpoint)}
}

// Append implements Store.
func (s *MemoryStore) Append(_ context.Context, c Checkpoint) error {
	if err := c.validate(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	list := s.byID[c.Customer]
	if n := len(list); n > 0 && list[n-1].Anchor.Seq >= c.Anchor.Seq {
		return fmt.Errorf("%w: seq %d, latest is %d", ErrStale, c.Anchor.Seq, list[n-1].Anchor.Seq)
	}
	s.byID[c.Customer] = append(list, c.clone())
	return nil
}

// List implements Store.
func (s *MemoryStore) List(_ context.Context, customer eventlog.CustomerID) ([]Checkpoint, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	list := s.byID[customer]
	if len(list) == 0 {
		return nil, nil
	}
	out := make([]Checkpoint, len(list))
	for i, c := range list {
		out[i] = c.clone()
	}
	return out, nil
}

// Latest implements Store.
func (s *MemoryStore) Latest(_ context.Context, customer eventlog.CustomerID) (Checkpoint, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	list := s.byID[customer]
	if len(list) == 0 {
		return Checkpoint{}, false, nil
	}
	return list[len(list)-1].clone(), true, nil
}

// clone returns c with its own copy of the signature.
func (c Checkpoint) clone() Checkpoint {
	c.Signature = append([]byte(nil), c.Signature...)
	return c
}
