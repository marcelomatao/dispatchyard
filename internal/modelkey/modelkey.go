// Package modelkey starts model calls' leases with a key for their model
// account from the vault, and revokes each key once its lease is
// released. The broker never holds a key: the vault gives it a wrap, a
// single-use token that only the step trades for the key, at the vault.
// The wrap is never logged, recorded or put in an error.
package modelkey

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/lease"
)

// DefaultUnwrapWithin is how long a step has to trade its wrap for the key.
const DefaultUnwrapWithin = 2 * time.Minute

// ErrVault is returned when the vault issues no key: the step does not
// start, and its lease stays granted.
var ErrVault = errors.New("modelkey: the vault issued no key")

// Issued is a key the vault issued: its wrap, and its id and end.
type Issued struct {
	Wrapped string
	Key     lease.Key
}

// Vault issues and revokes model accounts' keys.
type Vault interface {
	// IssueKey issues a key for account, for customer c's lease id, wrapped so that
	// it is traded for the key within the time given.
	IssueKey(ctx context.Context, c eventlog.CustomerID, id, account string, within time.Duration) (Issued, error)
	// RevokeKey revokes the key with the vault's id keyID, which a lease of
	// customer c had for account, and no key of another.
	RevokeKey(ctx context.Context, c eventlog.CustomerID, account, keyID string) error
}

// Options configure New.
type Options struct {
	// Vault issues the keys. Nil starts model calls with no key.
	Vault Vault
	// Address is the vault's address as steps reach it, to trade the wrap.
	// Empty issues no key: a step has its own, or none.
	Address string
	// UnwrapWithin is how long a step has to trade its wrap; zero means
	// DefaultUnwrapWithin.
	UnwrapWithin time.Duration
	// Lease configures the leases' service.
	Lease lease.Options
}

// Service starts model calls and revokes their keys.
type Service struct {
	leases  *lease.Service
	vault   Vault
	address string
	within  time.Duration
	clock   func() time.Time

	mu sync.Mutex
	// retry is when each lease whose key the vault did not revoke is tried
	// again, and how long it waited last.
	retry map[string]retryAt
}

// New returns a Service on store.
func New(store eventlog.Store, opts Options) *Service {
	within := opts.UnwrapWithin
	if within <= 0 {
		within = DefaultUnwrapWithin
	}
	clock := opts.Lease.Clock
	if clock == nil {
		clock = time.Now
	}
	return &Service{leases: lease.NewService(store, opts.Lease), vault: opts.Vault, address: opts.Address,
		within: within, clock: clock, retry: map[string]retryAt{}}
}

// Bounds of a revoke.
const (
	// RevokeTimeout bounds one call to the vault to revoke a key.
	RevokeTimeout = 10 * time.Second
	// The first and the longest wait before a key the vault did not
	// revoke is tried again.
	retryFirst = 5 * time.Second
	retryMost  = time.Hour
)

type retryAt struct {
	at   time.Time
	wait time.Duration
}

// UnrevokedError is Start's error when its lease could not start once
// its key was issued, and the key could not be revoked either, so it
// lives until it expires. Its text is the start's alone: the revoke's
// error, which may name the vault's insides, is for the broker's log.
type UnrevokedError struct {
	KeyID         string
	Start, Revoke error
}

func (e *UnrevokedError) Error() string { return e.Start.Error() }
func (e *UnrevokedError) Unwrap() error { return e.Start }

// revoke revokes keyID, a key of customer c's account, within
// RevokeTimeout, even after ctx is cancelled.
func (s *Service) revoke(ctx context.Context, c eventlog.CustomerID, account, keyID string) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), RevokeTimeout)
	defer cancel()
	return s.vault.RevokeKey(ctx, c, account, keyID)
}

// Started is a model call's lease once its step started: the lease, and
// the wrap of its key with the vault's address to trade it at, both empty
// with no vault.
type Started struct {
	Lease        lease.Lease
	Wrapped      string
	VaultAddress string
}

// Start starts h's own granted lease id, which holds a model account,
// with a new key for the account. It refuses what lease.Service.Startable
// does. If the vault issues no key, it gives ErrVault and starts nothing;
// if the lease cannot start once the key is issued, the key is revoked.
//
// With own, the step got its key from the vault itself: the vault is not
// asked for one, and own is recorded, to be revoked once the lease is
// released.
func (s *Service) Start(ctx context.Context, h lease.Holder, id string, own *lease.Key) (Started, error) {
	l, err := s.leases.Startable(ctx, h, id)
	if err != nil {
		return Started{}, err
	}
	if s.vault == nil || s.address == "" || own != nil {
		l, err := s.leases.StartAccount(ctx, h, id, own)
		return Started{Lease: l}, err
	}
	issued, err := s.vault.IssueKey(ctx, h.Customer, id, l.Account, s.within)
	if err != nil {
		return Started{}, fmt.Errorf("%w for lease %s: %w", ErrVault, id, err)
	}
	if l, err = s.leases.StartAccount(ctx, h, id, &issued.Key); err != nil {
		if rerr := s.revoke(ctx, h.Customer, l.Account, issued.Key.ID); rerr != nil {
			return Started{}, &UnrevokedError{KeyID: issued.Key.ID, Start: err, Revoke: rerr}
		}
		return Started{}, err
	}
	return Started{Lease: l, Wrapped: issued.Wrapped, VaultAddress: s.address}, nil
}

// RevokeReleased revokes the key of each of customer c's released leases
// whose key is not revoked yet, records each revoke, and returns how many.
// A key the vault does not revoke is tried again later, waiting twice as
// long each time up to an hour. The first one it does not revoke ends the
// pass, since the vault may be down: the sweep that calls it waits at
// most RevokeTimeout for it.
func (s *Service) RevokeReleased(ctx context.Context, c eventlog.CustomerID) (int, error) {
	if s.vault == nil {
		return 0, nil
	}
	var due []lease.Lease
	if err := s.leases.Read(ctx, c, func(v *lease.View) { due = v.Unrevoked() }); err != nil {
		return 0, fmt.Errorf("modelkey: revoke: %w", err)
	}
	n := 0
	var errs []error
	for _, l := range due {
		if !s.due(l.ID) {
			continue
		}
		if err := s.revoke(ctx, c, l.Account, l.KeyID); err != nil {
			s.later(l.ID)
			errs = append(errs, fmt.Errorf("modelkey: revoke key %s of lease %s: %w", l.KeyID, l.ID, err))
			break
		}
		s.mu.Lock()
		delete(s.retry, l.ID)
		s.mu.Unlock()
		if err := s.leases.KeyRevoked(ctx, c, l.ID); err != nil {
			errs = append(errs, err)
			continue
		}
		n++
	}
	return n, errors.Join(errs...)
}

// due reports whether lease id's key may be tried now.
func (s *Service) due(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.retry[id]
	return !ok || !s.clock().Before(r.at)
}

// later puts off lease id's next try, twice as long as the last.
func (s *Service) later(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	wait := min(max(2*s.retry[id].wait, retryFirst), retryMost)
	s.retry[id] = retryAt{at: s.clock().Add(wait), wait: wait}
}
