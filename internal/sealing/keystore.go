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
	// ErrKeyChanged is returned by Replace when the key is not the one to
	// replace.
	ErrKeyChanged = errors.New("sealing: the customer's key changed")
	// ErrKeyDestroyed is returned for a customer whose key was destroyed:
	// their sealed fields no longer open and they get no new key.
	ErrKeyDestroyed = errors.New("sealing: customer key was destroyed")
)

// KeyStore keeps each customer's data key, wrapped by the master key. It never
// sees a key it could use: only the master key unwraps what it stores.
type KeyStore interface {
	// Get returns the customer's wrapped key, or an error matching ErrNoKey,
	// or ErrKeyDestroyed after Destroy.
	Get(ctx context.Context, customer eventlog.CustomerID) ([]byte, error)
	// Put stores a wrapped key for a customer that has none, or returns an
	// error matching ErrKeyExists. It never replaces a key, so two brokers that
	// race to create a customer's first key end up sharing the winner's.
	// After Destroy it returns an error matching ErrKeyDestroyed.
	Put(ctx context.Context, customer eventlog.CustomerID, wrapped []byte) error
	// Replace puts next in the place of was, the customer's wrapped key, with
	// no copy of was kept, or returns an error matching ErrKeyChanged when the
	// customer has another by now. Writers in several processes may still
	// replace each other's: the last one stands.
	Replace(ctx context.Context, customer eventlog.CustomerID, was, next []byte) error
	// Destroy deletes the customer's wrapped key, with no copy kept, and leaves
	// a tombstone so the customer is never given a new key. Destroying a
	// customer with no key, or one already destroyed, leaves the tombstone too.
	Destroy(ctx context.Context, customer eventlog.CustomerID) error
}

// MemoryKeyStore is a KeyStore in memory, for tests and for a broker that keeps
// nothing between runs. It is safe for concurrent use.
type MemoryKeyStore struct {
	mu        sync.Mutex
	keys      map[eventlog.CustomerID][]byte
	destroyed map[eventlog.CustomerID]bool
}

var _ KeyStore = (*MemoryKeyStore)(nil)

// NewMemoryKeyStore returns an empty MemoryKeyStore.
func NewMemoryKeyStore() *MemoryKeyStore {
	return &MemoryKeyStore{
		keys:      make(map[eventlog.CustomerID][]byte),
		destroyed: make(map[eventlog.CustomerID]bool),
	}
}

// Get returns a copy of the customer's wrapped key.
func (s *MemoryKeyStore) Get(_ context.Context, customer eventlog.CustomerID) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.destroyed[customer] {
		return nil, fmt.Errorf("%w: %q", ErrKeyDestroyed, customer)
	}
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
	if s.destroyed[customer] {
		return fmt.Errorf("%w: %q", ErrKeyDestroyed, customer)
	}
	if _, ok := s.keys[customer]; ok {
		return fmt.Errorf("%w: %q", ErrKeyExists, customer)
	}
	s.keys[customer] = bytes.Clone(wrapped)
	return nil
}

// Replace puts a copy of next in the place of was, and overwrites it.
func (s *MemoryKeyStore) Replace(_ context.Context, customer eventlog.CustomerID, was, next []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.destroyed[customer] {
		return fmt.Errorf("%w: %q", ErrKeyDestroyed, customer)
	}
	if !bytes.Equal(s.keys[customer], was) {
		return fmt.Errorf("%w: %q", ErrKeyChanged, customer)
	}
	clear(s.keys[customer])
	s.keys[customer] = bytes.Clone(next)
	return nil
}

// Destroy overwrites and deletes the customer's wrapped key and leaves a
// tombstone.
func (s *MemoryKeyStore) Destroy(_ context.Context, customer eventlog.CustomerID) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	clear(s.keys[customer])
	delete(s.keys, customer)
	s.destroyed[customer] = true
	return nil
}
