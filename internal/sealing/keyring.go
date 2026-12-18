package sealing

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
)

// Versions and purposes of what a Keyring seals. The purpose goes into the
// additional data, so a wrapped key can never be opened as a field or the
// other way round.
const (
	sealedVersion  byte = 1 // a field sealed by a data key
	wrappedVersion byte = 1 // a data key wrapped by the master key

	purposeField = "dispatchyard/sealing/field"
	purposeKey   = "dispatchyard/sealing/key"
)

// KeyDestroyedType is the CloudEvents type of the event that records a
// destroyed customer key. Its Data is empty: it holds no key material. The
// caller appends it to the customer's log, then calls DestroyKey; DestroyKey
// may be repeated, so a crash between the two is repaired by calling it again
// for every such event when the log is replayed.
const KeyDestroyedType = "dev.dispatchyard.sealing.key_destroyed"

// Errors from Keyring.
var (
	// ErrNoCustomer is returned for an empty customer id.
	ErrNoCustomer = errors.New("sealing: empty customer id")
	// ErrDecrypt is returned for a sealed field that does not open: it was
	// changed, or sealed for another customer or another binding.
	ErrDecrypt = errors.New("sealing: field does not open with this customer and binding")
	// ErrKeyUnwrap is returned for a stored data key that the master key does
	// not unwrap: another master key wrapped it, it was filed under another
	// customer, or it was changed.
	ErrKeyUnwrap = errors.New("sealing: customer key does not unwrap with this master key")
)

// Keyring seals sensitive fields with a data key per customer. Data keys are
// 32 random bytes, kept in a KeyStore only wrapped by the master key, with the
// customer id bound in, so a wrapped key filed under another customer does not
// unwrap. A customer's key is made by its first Encrypt. Nothing is cached:
// every call reads the store, so a change there takes effect at once.
type Keyring struct {
	master *MasterKey
	store  KeyStore
}

// NewKeyring returns a Keyring that wraps data keys with master and keeps them
// in store.
func NewKeyring(master *MasterKey, store KeyStore) *Keyring {
	return &Keyring{master: master, store: store}
}

// Encrypt seals plaintext for customer, creating the customer's key on first
// use. After DestroyKey it fails with ErrKeyDestroyed: a destroyed customer is
// never given a new key. binding names where the field belongs, for example the event id and
// the field name; Decrypt must be given the same customer and binding, so a
// sealed field copied to another customer, event or field does not open. The
// result is a version byte, a random nonce and the AES-256-GCM ciphertext.
func (k *Keyring) Encrypt(ctx context.Context, customer eventlog.CustomerID, plaintext, binding []byte) ([]byte, error) {
	key, err := k.dataKey(ctx, customer, true /* create */)
	if err != nil {
		return nil, err
	}
	defer clear(key)
	return seal(key, sealedVersion, plaintext, fieldAD(customer, binding))
}

// Decrypt opens a field sealed by Encrypt for the same customer and binding.
// It returns an error matching ErrDecrypt when the field was changed or sealed
// for another customer or binding, ErrNoKey when the customer has no key, and
// ErrKeyDestroyed when the customer's key was destroyed.
func (k *Keyring) Decrypt(ctx context.Context, customer eventlog.CustomerID, sealed, binding []byte) ([]byte, error) {
	key, err := k.dataKey(ctx, customer, false /* create */)
	if err != nil {
		return nil, err
	}
	defer clear(key)
	plaintext, err := open(key, sealedVersion, sealed, fieldAD(customer, binding))
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrDecrypt, err)
	}
	return plaintext, nil
}

// EnsureKey makes the customer's key when they have none yet, as their
// first Encrypt would, and checks the key they have unwraps. It returns
// ErrKeyDestroyed for a customer whose key was destroyed, who is never
// given a new one.
func (k *Keyring) EnsureKey(ctx context.Context, customer eventlog.CustomerID) error {
	key, err := k.dataKey(ctx, customer, true /* create */)
	clear(key)
	return err
}

// DestroyKey deletes the customer's data key, so every field sealed for them
// no longer opens, while the sealed bytes, and the log's hash chain over them,
// stay as they were. Afterwards Encrypt and Decrypt for the customer fail with
// ErrKeyDestroyed. It may be called again, and for a customer with no key. The
// caller records the destruction in the log; see KeyDestroyedType.
func (k *Keyring) DestroyKey(ctx context.Context, customer eventlog.CustomerID) error {
	if customer == "" {
		return ErrNoCustomer
	}
	if err := k.store.Destroy(ctx, customer); err != nil {
		return fmt.Errorf("sealing: destroy key for %q: %w", customer, err)
	}
	return nil
}

// dataKey returns the customer's unwrapped data key, making and storing one
// first when create is set and the customer has none.
func (k *Keyring) dataKey(ctx context.Context, customer eventlog.CustomerID, create bool) ([]byte, error) {
	if customer == "" {
		return nil, ErrNoCustomer
	}
	wrapped, err := k.store.Get(ctx, customer)
	if create && errors.Is(err, ErrNoKey) {
		wrapped, err = k.newKey(ctx, customer)
	}
	if err != nil {
		return nil, fmt.Errorf("sealing: key for %q: %w", customer, err)
	}
	key, err := open(k.master.key[:], wrappedVersion, wrapped, keyAD(customer))
	if err != nil {
		return nil, fmt.Errorf("%w: customer %q: %w", ErrKeyUnwrap, customer, err)
	}
	return key, nil
}

// newKey makes a data key for customer and stores it wrapped. When another
// writer stored one first, it returns that one instead.
func (k *Keyring) newKey(ctx context.Context, customer eventlog.CustomerID) ([]byte, error) {
	key := make([]byte, KeySize)
	defer clear(key)
	if _, err := rand.Read(key); err != nil {
		return nil, fmt.Errorf("generate data key: %w", err)
	}
	wrapped, err := seal(k.master.key[:], wrappedVersion, key, keyAD(customer))
	if err != nil {
		return nil, err
	}
	err = k.store.Put(ctx, customer, wrapped)
	if errors.Is(err, ErrKeyExists) {
		return k.store.Get(ctx, customer)
	}
	if err != nil {
		return nil, err
	}
	return wrapped, nil
}

func fieldAD(customer eventlog.CustomerID, binding []byte) []byte {
	return additionalData([]byte(purposeField), []byte(customer), binding)
}

func keyAD(customer eventlog.CustomerID) []byte {
	return additionalData([]byte(purposeKey), []byte(customer))
}
