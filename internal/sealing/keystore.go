package sealing

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
)

// Errors a KeyStore returns, wrapped or as they are.
var (
	// ErrNoKey is returned for a customer that has no data key yet.
	ErrNoKey = errors.New("sealing: customer has no key")
	// ErrKeyExists is returned by Put for a customer that already has a key.
	ErrKeyExists = errors.New("sealing: customer already has a key")
)

// KeyStore keeps each customer's data key, wrapped by the master key. It never
// sees a key it could use: only the master key unwraps what it stores.
type KeyStore interface {
	// Get returns the customer's wrapped key, or an error matching ErrNoKey.
	Get(ctx context.Context, customer eventlog.CustomerID) ([]byte, error)
	// Put stores a wrapped key for a customer that has none, or returns an
	// error matching ErrKeyExists. It never replaces a key, so two brokers that
	// race to create a customer's first key end up sharing the winner's.
	Put(ctx context.Context, customer eventlog.CustomerID, wrapped []byte) error
}

// MemoryKeyStore is a KeyStore in memory, for tests and for a broker that keeps
// nothing between runs. It is safe for concurrent use.
type MemoryKeyStore struct {
	mu   sync.Mutex
	keys map[eventlog.CustomerID][]byte
}

var _ KeyStore = (*MemoryKeyStore)(nil)

// NewMemoryKeyStore returns an empty MemoryKeyStore.
func NewMemoryKeyStore() *MemoryKeyStore {
	return &MemoryKeyStore{keys: make(map[eventlog.CustomerID][]byte)}
}

// Get returns a copy of the customer's wrapped key.
func (s *MemoryKeyStore) Get(_ context.Context, customer eventlog.CustomerID) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	wrapped, ok := s.keys[customer]
	if !ok {
		return nil, fmt.Errorf("%w: %q", ErrNoKey, customer)
	}
	return bytes.Clone(wrapped), nil
}

// Put stores a copy of wrapped for a customer that has no key.
func (s *MemoryKeyStore) Put(_ context.Context, customer eventlog.CustomerID, wrapped []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.keys[customer]; ok {
		return fmt.Errorf("%w: %q", ErrKeyExists, customer)
	}
	s.keys[customer] = bytes.Clone(wrapped)
	return nil
}
