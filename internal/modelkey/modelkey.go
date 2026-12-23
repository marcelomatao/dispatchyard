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
	// IssueKey issues a key for account, for lease id, wrapped so that
	// it is traded for the key within the time given.
	IssueKey(ctx context.Context, id, account string, within time.Duration) (Issued, error)
	// RevokeKey revokes the key with the vault's id keyID.
	RevokeKey(ctx context.Context, keyID string) error
}

// Options configure New.
type Options struct {
	// Vault issues the keys. Nil starts model calls with no key.
	Vault Vault
	// Address is the vault's address as steps reach it, to trade the wrap.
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
}

// New returns a Service on store.
func New(store eventlog.Store, opts Options) *Service {
	within := opts.UnwrapWithin
	if within <= 0 {
		within = DefaultUnwrapWithin
	}
	return &Service{leases: lease.NewService(store, opts.Lease), vault: opts.Vault, address: opts.Address, within: within}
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
func (s *Service) Start(ctx context.Context, h lease.Holder, id string) (Started, error) {
	l, err := s.leases.Startable(ctx, h, id)
	if err != nil {
		return Started{}, err
	}
	if s.vault == nil {
		l, err := s.leases.StartAccount(ctx, h, id, nil)
		return Started{Lease: l}, err
	}
	issued, err := s.vault.IssueKey(ctx, id, l.Account, s.within)
	if err != nil {
		return Started{}, fmt.Errorf("%w for lease %s: %w", ErrVault, id, err)
	}
	if l, err = s.leases.StartAccount(ctx, h, id, &issued.Key); err != nil {
		if rerr := s.vault.RevokeKey(context.WithoutCancel(ctx), issued.Key.ID); rerr != nil {
			err = errors.Join(err, fmt.Errorf("modelkey: revoke the unused key %s: %w", issued.Key.ID, rerr))
		}
		return Started{}, err
	}
	return Started{Lease: l, Wrapped: issued.Wrapped, VaultAddress: s.address}, nil
}

// RevokeReleased revokes the key of each of customer c's released leases
// whose key is not revoked yet, records each revoke, and returns how many.
// A key the vault does not revoke stays listed, to try again.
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
		if err := s.vault.RevokeKey(ctx, l.KeyID); err != nil {
			errs = append(errs, fmt.Errorf("modelkey: revoke key %s of lease %s: %w", l.KeyID, l.ID, err))
			continue
		}
		if err := s.leases.KeyRevoked(ctx, c, l.ID); err != nil {
			errs = append(errs, err)
			continue
		}
		n++
	}
	return n, errors.Join(errs...)
}
