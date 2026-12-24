package lease

import (
	"context"
	"fmt"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
)

// The events of a model call's key. The key itself is never in the log:
// only the vault's id of it, which is not a secret.
const (
	// TypeKeyIssued: {"lease_id", "key_id", "expires_at"}, the vault
	// issued a key for the model account the lease holds, as its step
	// started.
	TypeKeyIssued = "dev.dispatchyard.lease.key_issued"
	// TypeKeyRevoked: {"lease_id", "key_id"}, the vault revoked the key,
	// once its lease was released.
	TypeKeyRevoked = "dev.dispatchyard.lease.key_revoked"
)

// Key is a key a vault issued for a lease's model account: its id at the
// vault, never the key, and when it stops working by itself.
type Key struct {
	ID        string
	ExpiresAt time.Time
}

type keyData struct {
	LeaseID   string    `json:"lease_id"`
	KeyID     string    `json:"key_id"`
	ExpiresAt time.Time `json:"expires_at,omitzero"`
}

func keyIssued(c eventlog.CustomerID, id string, k Key, at time.Time) eventlog.Event {
	return newEvent(c, brokerActor, TypeKeyIssued, id, at, keyData{LeaseID: id, KeyID: k.ID, ExpiresAt: k.ExpiresAt.UTC()})
}

func keyRevoked(c eventlog.CustomerID, id, keyID string, at time.Time) eventlog.Event {
	return newEvent(c, brokerActor, TypeKeyRevoked, id, at, keyData{LeaseID: id, KeyID: keyID})
}

// applyKey applies a key's event. A lease has at most one key, issued as
// its step starts and revoked once.
func (v *View) applyKey(e eventlog.Event) error {
	var d keyData
	if err := decode(e, &d); err != nil {
		return err
	}
	l, ok := v.leases[d.LeaseID]
	switch {
	case !ok || l.Account == "" || d.KeyID == "":
		return fmt.Errorf("lease: %s for lease %q, which holds no model account", e.Type, d.LeaseID)
	case e.Type == TypeKeyIssued && (l.KeyID != "" || l.State != Running):
		return fmt.Errorf("lease: a key issued for lease %q, which has one or is not running", d.LeaseID)
	case e.Type == TypeKeyIssued:
		l.KeyID, l.KeyExpiresAt = d.KeyID, d.ExpiresAt
	case l.KeyID != d.KeyID || l.KeyRevoked:
		return fmt.Errorf("lease: key %q of lease %q revoked, which it does not hold or twice", d.KeyID, d.LeaseID)
	default:
		l.KeyRevoked = true
	}
	return nil
}

// Unrevoked returns the released leases whose key is not revoked yet.
func (v *View) Unrevoked() []Lease {
	var out []Lease
	for _, l := range v.Leases() {
		if l.State == Released && l.KeyID != "" && !l.KeyRevoked {
			out = append(out, l)
		}
	}
	return out
}

// Startable returns h's own lease id when its agent may start it itself:
// it is granted and holds a model account. A lease that is not h's agent's
// gives ErrNoLease; one that holds a machine, which its node agent starts,
// or is not granted, ErrMove.
func (s *Service) Startable(ctx context.Context, h Holder, id string) (Lease, error) {
	var out Lease
	var err error
	if rerr := s.Read(ctx, h.Customer, func(v *View) { out, err = startable(v, h, id) }); rerr != nil {
		return Lease{}, fmt.Errorf("lease: start: %w", rerr)
	}
	return out, err
}

func startable(v *View, h Holder, id string) (Lease, error) {
	l, ok := v.Lease(id)
	switch {
	case !ok || h.Agent == "" || l.Agent != h.Agent:
		return Lease{}, ErrNoLease
	case l.Account == "" && l.State == Granted:
		return Lease{}, fmt.Errorf("%w: lease %s holds machine %s, whose node agent or runner starts it", ErrHoldsMachine, id, l.Machine)
	case l.State != Granted:
		return Lease{}, fmt.Errorf("%w: lease %s is %s, not granted", ErrMove, id, l.State)
	}
	return l, nil
}

// StartAccount moves h's own granted lease id, which holds a model
// account, to running, by its agent, with the key the vault issued for
// its step, if any, in the same append. It refuses what Startable does,
// and a key that another lease has.
func (s *Service) StartAccount(ctx context.Context, h Holder, id string, key *Key) (Lease, error) {
	var out Lease
	_, err := s.logs.append(ctx, h.Customer, func(v *View) ([]eventlog.Event, error) {
		if _, err := startable(v, h, id); err != nil {
			return nil, err
		}
		now := s.clock()
		events := []eventlog.Event{started(h.Customer, "agent:"+h.Agent, id, now)}
		if key != nil {
			for _, l := range v.Leases() {
				if l.KeyID == key.ID {
					return nil, fmt.Errorf("%w: lease %s's key is another lease's", ErrMove, id)
				}
			}
			events = append(events, keyIssued(h.Customer, id, *key, now))
		}
		return events, nil
	}, func(v *View) { out, _ = v.Lease(id) })
	if err != nil {
		return Lease{}, fmt.Errorf("lease: start: %w", err)
	}
	return out, nil
}

// KeyRevoked records that the key of customer c's released lease id was
// revoked at the vault.
func (s *Service) KeyRevoked(ctx context.Context, c eventlog.CustomerID, id string) error {
	_, err := s.logs.append(ctx, c, func(v *View) ([]eventlog.Event, error) {
		l, ok := v.Lease(id)
		if !ok || l.KeyID == "" || l.KeyRevoked || l.State != Released {
			return nil, fmt.Errorf("%w: lease %s has no key to revoke", ErrMove, id)
		}
		return []eventlog.Event{keyRevoked(c, id, l.KeyID, s.clock())}, nil
	}, func(*View) {})
	if err != nil {
		return fmt.Errorf("lease: key revoked: %w", err)
	}
	return nil
}
