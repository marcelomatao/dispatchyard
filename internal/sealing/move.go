package sealing

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
)

const (
	movedVersion byte = 1 // a customer's key sealed for a move
	purposeMove       = "dispatchyard/sealing/move"

	// The first byte of what is sealed for a move: what the customer had.
	movedNoKey     byte = 0
	movedKey       byte = 1 // followed by the data key
	movedDestroyed byte = 2
)

// ErrMove is returned for a moved key that does not open: another transfer
// key sealed it, or it, or what it was bound to, was changed.
var ErrMove = errors.New("sealing: the moved key does not open with this transfer key")

// HasKey reports whether the key store has a key for customer, or had one
// that was destroyed.
func (k *Keyring) HasKey(ctx context.Context, customer eventlog.CustomerID) (bool, error) {
	_, err := k.store.Get(ctx, customer)
	switch {
	case errors.Is(err, ErrNoKey):
		return false, nil
	case err != nil && !errors.Is(err, ErrKeyDestroyed):
		return false, fmt.Errorf("sealing: key for %q: %w", customer, err)
	}
	return true, nil
}

// HasField reports whether e has a field that a Keyring sealed. Every type
// of event that has one keeps it in its JSON data as "sealed".
func HasField(e eventlog.Event) bool {
	var d struct {
		Sealed []byte `json:"sealed"`
	}
	return json.Unmarshal(e.Data, &d) == nil && len(d.Sealed) > 0
}

// SealForMove returns customer's data key sealed by transfer, for the keyring
// of another broker to take in with TakeMoved. A customer with no key yet, or
// whose key was destroyed, moves as such. binding is what the key is moved
// with; TakeMoved must be given the same.
func (k *Keyring) SealForMove(ctx context.Context, customer eventlog.CustomerID, transfer *MasterKey, binding []byte) ([]byte, error) {
	moved := []byte{movedKey}
	key, err := k.dataKey(ctx, customer, false /* create */)
	defer clear(key)
	switch {
	case errors.Is(err, ErrNoKey):
		moved[0] = movedNoKey
	case errors.Is(err, ErrKeyDestroyed):
		moved[0] = movedDestroyed
	case err != nil:
		return nil, err
	}
	moved = append(moved, key...)
	defer clear(moved)
	return seal(transfer.key[:], movedVersion, moved, moveAD(customer, binding))
}

// TakeMoved keeps for customer the key that SealForMove sealed, wrapped by
// this keyring's own master key. It may be repeated. It returns an error
// matching ErrMove when sealed does not open, ErrKeyExists when the customer
// has another key here, and ErrKeyDestroyed when theirs was destroyed here
// and not there.
func (k *Keyring) TakeMoved(ctx context.Context, customer eventlog.CustomerID, transfer *MasterKey, binding, sealed []byte) error {
	if customer == "" {
		return ErrNoCustomer
	}
	moved, err := open(transfer.key[:], movedVersion, sealed, moveAD(customer, binding))
	if err != nil {
		return fmt.Errorf("%w: %w", ErrMove, err)
	}
	defer clear(moved)
	switch {
	case len(moved) == 1 && moved[0] == movedNoKey:
		return nil
	case len(moved) == 1 && moved[0] == movedDestroyed:
		return k.DestroyKey(ctx, customer)
	case len(moved) != 1+KeySize || moved[0] != movedKey:
		return fmt.Errorf("%w: it holds no key", ErrMove)
	}
	wrapped, err := seal(k.master.key[:], wrappedVersion, moved[1:], keyAD(customer))
	if err != nil {
		return err
	}
	err = k.store.Put(ctx, customer, wrapped)
	if errors.Is(err, ErrKeyExists) {
		has, herr := k.dataKey(ctx, customer, false /* create */)
		defer clear(has)
		if herr == nil && subtle.ConstantTimeCompare(has, moved[1:]) == 1 {
			return nil
		}
	}
	if err != nil {
		return fmt.Errorf("sealing: keep the moved key of %q: %w", customer, err)
	}
	return nil
}

func moveAD(customer eventlog.CustomerID, binding []byte) []byte {
	return additionalData([]byte(purposeMove), []byte(customer), binding)
}
