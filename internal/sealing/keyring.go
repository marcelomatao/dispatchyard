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
	sealedVersion  byte = 1 // a field sealed by a whole data key
	sealedByRecord byte = 2 // a field sealed by its record's key
	wrappedVersion byte = 1 // a whole data key wrapped by the master key
	wrappedTree    byte = 2 // a customer's tree of keys wrapped by it

	purposeField = "dispatchyard/sealing/field"
	purposeKey   = "dispatchyard/sealing/key"
	purposeTree  = "dispatchyard/sealing/tree/"
)

// KeyDestroyedType is the CloudEvents type of the event that records a
// destroyed customer key. Its Data, if any, is the JSON {"by"}, a name nobody
// checked: it holds no key material. The caller appends it to the customer's log, then calls DestroyKey; DestroyKey
// may be repeated, so a crash between the two is repaired by calling it again
// for every such event when the log is replayed.
const KeyDestroyedType = "dev.dispatchyard.sealing.key_destroyed"

// RecordRemovedType is the CloudEvents type of the event that records a
// removed record, with the JSON data {"record", "by"}. As with KeyDestroyedType,
// the caller appends it first, and repeats RemoveRecord for every such event
// when the log is replayed.
const RecordRemovedType = "dev.dispatchyard.sealing.record_removed"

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

// Keyring seals sensitive fields with keys of their customer's own, one for
// each record (see records.go). The customer's 32 random bytes that they come
// from are kept in a KeyStore only wrapped by the master key, with the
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

// Encrypt seals plaintext for customer, as a field of record, creating the
// customer's key on first use. After DestroyKey it fails with ErrKeyDestroyed:
// a destroyed customer is never given a new key; and after RemoveRecord with
// ErrRecordRemoved. record is what is removed as one, such as a blocker with
// its answers, by its id. binding names where the field belongs in it, for
// example the event's type and the blocker's id; Decrypt must be given the same
// customer, record and binding, so a sealed field copied to another does not
// open. The result is a version byte, a random nonce and the AES-256-GCM
// ciphertext.
func (k *Keyring) Encrypt(ctx context.Context, customer eventlog.CustomerID, record string, plaintext, binding []byte) ([]byte, error) {
	key, version, err := k.fieldKey(ctx, customer, record, true /* create */)
	if err != nil {
		return nil, err
	}
	defer clear(key)
	return seal(key, version, plaintext, fieldAD(customer, version, record, binding))
}

// Decrypt opens a field sealed by Encrypt for the same customer, record and
// binding. It returns an error matching ErrDecrypt when the field was changed
// or sealed for another of them, ErrNoKey when the customer has no key,
// ErrRecordRemoved when the record was removed and ErrKeyDestroyed when the
// customer's key was destroyed.
func (k *Keyring) Decrypt(ctx context.Context, customer eventlog.CustomerID, record string, sealed, binding []byte) ([]byte, error) {
	key, version, err := k.fieldKey(ctx, customer, record, false /* create */)
	if err != nil {
		return nil, err
	}
	defer clear(key)
	plaintext, err := open(key, version, sealed, fieldAD(customer, version, record, binding))
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrDecrypt, err)
	}
	return plaintext, nil
}

func (k *Keyring) fieldKey(ctx context.Context, customer eventlog.CustomerID, record string, create bool) ([]byte, byte, error) {
	keys, _, err := k.dataKeys(ctx, customer, create)
	if err != nil {
		return nil, 0, err
	}
	defer keys.clear()
	return keys.field(record)
}

// EnsureKey makes the customer's key when they have none yet, as their
// first Encrypt would, and checks the key they have unwraps. It returns
// ErrKeyDestroyed for a customer whose key was destroyed, who is never
// given a new one.
func (k *Keyring) EnsureKey(ctx context.Context, customer eventlog.CustomerID) error {
	keys, _, err := k.dataKeys(ctx, customer, true /* create */)
	keys.clear()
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

// dataKeys returns the customer's unwrapped keys, with what they were wrapped
// as, making and storing them first when create is set and the customer has
// none.
func (k *Keyring) dataKeys(ctx context.Context, customer eventlog.CustomerID, create bool) (dataKeys, []byte, error) {
	if customer == "" {
		return dataKeys{}, nil, ErrNoCustomer
	}
	wrapped, err := k.store.Get(ctx, customer)
	if create && errors.Is(err, ErrNoKey) {
		wrapped, err = k.newKey(ctx, customer)
	}
	if err != nil {
		return dataKeys{}, nil, fmt.Errorf("sealing: key for %q: %w", customer, err)
	}
	version := wrappedVersion
	if len(wrapped) > 0 && wrapped[0] == wrappedTree {
		version = wrappedTree
	}
	b, err := open(k.master.key[:], version, wrapped, keyAD(customer))
	if err != nil {
		return dataKeys{}, nil, fmt.Errorf("%w: customer %q: %w", ErrKeyUnwrap, customer, err)
	}
	defer clear(b)
	keys, err := decodeKeys(version, b)
	return keys, wrapped, err
}

// wrap returns keys wrapped by the master key for customer.
func (k *Keyring) wrap(customer eventlog.CustomerID, keys dataKeys) ([]byte, error) {
	version, b := keys.encode()
	defer clear(b)
	return seal(k.master.key[:], version, b, keyAD(customer))
}

// newKey makes a tree of keys for customer and stores its root wrapped. When
// another writer stored one first, it returns that one instead.
func (k *Keyring) newKey(ctx context.Context, customer eventlog.CustomerID) ([]byte, error) {
	keys := dataKeys{nodes: make([]node, 1)}
	defer keys.clear()
	if _, err := rand.Read(keys.nodes[0].key[:]); err != nil {
		return nil, fmt.Errorf("generate data key: %w", err)
	}
	wrapped, err := k.wrap(customer, keys)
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

func fieldAD(customer eventlog.CustomerID, version byte, record string, binding []byte) []byte {
	if version == sealedVersion {
		return additionalData([]byte(purposeField), []byte(customer), binding)
	}
	return additionalData([]byte(purposeField), []byte(customer), []byte(record), binding)
}

func keyAD(customer eventlog.CustomerID) []byte {
	return additionalData([]byte(purposeKey), []byte(customer))
}
