package sealing

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
)

// A customer's key is the root of a tree, so that one record can be made
// unreadable and every other still opens. Each node has a key, and its two
// children's keys come from it by HMAC-SHA256, one way only. A record is a
// leaf: the path to it is the first bits of the hash of its id, and its
// fields are sealed with the leaf's key. At first the root alone is kept.
// Removing a record puts in the place of the node above it the siblings
// along its path: every other leaf's key still comes from one of them, and
// the removed one's from none. This is the puncturable pseudorandom function
// of Goldreich, Goldwasser and Micali's tree.

// depth is how many bits of a record's hash name its leaf: with 48, two of a
// million records share one by a chance of 1 in 500.
const depth = 48

// ErrRecordRemoved is returned for a record that was removed. It matches
// ErrKeyDestroyed: nothing opens the record's fields again.
var ErrRecordRemoved = fmt.Errorf("sealing: the record was removed: %w", ErrKeyDestroyed)

// ErrOldKey is returned by RemoveRecord for a customer whose key was made
// before records could be removed one by one.
var ErrOldKey = errors.New("sealing: this customer's key was made before records could be removed; only the whole customer can")

// ErrNoRoom is returned by RemoveRecord when the customer's key has no room
// to leave out one more record.
var ErrNoRoom = fmt.Errorf("sealing: this customer's key would be over %d bytes; only the whole customer can be removed", maxWrappedKey)

// node is one kept node of a customer's tree: the leaves whose path starts
// with the first bits bits of path, and the key theirs come from.
type node struct {
	bits byte
	path uint64 // the bits beyond bits are 0
	key  [KeySize]byte
}

const nodeSize = 1 + 8 + KeySize

// dataKeys are a customer's keys, as unwrapped. whole is a key made before
// records had keys of their own, which seals every field itself; otherwise
// nodes are the kept nodes of the customer's tree, none covering another.
type dataKeys struct {
	whole []byte
	nodes []node
}

func (k *dataKeys) clear() {
	clear(k.whole)
	clear(k.nodes)
}

// encode returns the version and the bytes that dataKeys are wrapped as.
func (k *dataKeys) encode() (version byte, b []byte) {
	if k.whole != nil {
		return wrappedVersion, slices.Clone(k.whole)
	}
	b = make([]byte, 0, len(k.nodes)*nodeSize)
	for _, n := range k.nodes {
		b = append(b, n.bits)
		b = binary.BigEndian.AppendUint64(b, n.path)
		b = append(b, n.key[:]...)
	}
	return wrappedTree, b
}

func decodeKeys(version byte, b []byte) (dataKeys, error) {
	switch {
	case version == wrappedVersion && len(b) == KeySize:
		return dataKeys{whole: slices.Clone(b)}, nil
	case version != wrappedTree || len(b)%nodeSize != 0:
		return dataKeys{}, fmt.Errorf("%w: it holds no keys", ErrKeyUnwrap)
	}
	var k dataKeys
	for ; len(b) > 0; b = b[nodeSize:] {
		n := node{bits: b[0], path: binary.BigEndian.Uint64(b[1:9])}
		if n.bits > depth || n.path&^prefix(n.bits) != 0 {
			return dataKeys{}, fmt.Errorf("%w: it holds no keys", ErrKeyUnwrap)
		}
		copy(n.key[:], b[9:nodeSize])
		k.nodes = append(k.nodes, n)
	}
	return k, nil
}

// prefix is the mask of a path's first bits bits.
func prefix(bits byte) uint64 { return ^uint64(0) << (64 - uint(bits)) }

func pathOf(record string) uint64 {
	sum := sha256.Sum256([]byte(record))
	return binary.BigEndian.Uint64(sum[:8]) & prefix(depth)
}

// cover returns the kept node that path's leaf is under, or -1.
func (k *dataKeys) cover(path uint64) int {
	return slices.IndexFunc(k.nodes, func(n node) bool { return path&prefix(n.bits) == n.path })
}

// field returns the key that record's fields are sealed with, and the
// version of what it seals.
func (k *dataKeys) field(record string) (key []byte, version byte, err error) {
	if k.whole != nil {
		return slices.Clone(k.whole), sealedVersion, nil
	}
	path := pathOf(record)
	i := k.cover(path)
	if i < 0 {
		return nil, 0, ErrRecordRemoved
	}
	n := k.nodes[i]
	for n.bits < depth {
		n = n.child(path>>(63-uint(n.bits))&1 == 1)
	}
	return n.key[:], sealedByRecord, nil
}

// child is n's child for a path that goes on with 1, when one is set, or 0.
func (n node) child(one bool) node {
	c := node{bits: n.bits + 1, path: n.path}
	h := hmac.New(sha256.New, n.key[:])
	if one {
		c.path |= 1 << (63 - uint(n.bits))
		_, _ = h.Write([]byte(purposeTree + "1"))
	} else {
		_, _ = h.Write([]byte(purposeTree + "0"))
	}
	h.Sum(c.key[:0])
	return c
}

// remove takes record's leaf out of the tree, and reports whether it was in.
func (k *dataKeys) remove(record string) bool {
	path := pathOf(record)
	i := k.cover(path)
	if i < 0 {
		return false
	}
	n := k.nodes[i]
	clear(k.nodes[i].key[:])
	k.nodes = slices.Delete(k.nodes, i, i+1)
	for n.bits < depth {
		one := path>>(63-uint(n.bits))&1 == 1
		k.nodes = append(k.nodes, n.child(!one))
		n = n.child(one)
	}
	return true
}

// RemoveRecord makes every field sealed for record unreadable, for good, and
// leaves the customer's other records as they are. Later, Encrypt and Decrypt
// for the record fail with ErrRecordRemoved. It may be repeated. The caller
// records the removal in the log first, once CanRemove finds nothing in the
// way; see RecordRemovedType. A customer with no key gets none: ErrNoKey.
//
// Two brokers that remove records at the same time may lose one of the two:
// the caller checks later, with StillOpen, and repeats it.
func (k *Keyring) RemoveRecord(ctx context.Context, customer eventlog.CustomerID, record string) error {
	for {
		was, next, err := k.without(ctx, customer, record)
		if err != nil || next == nil {
			return err
		}
		if err := k.store.Replace(ctx, customer, was, next); !errors.Is(err, ErrKeyChanged) {
			if err != nil {
				return fmt.Errorf("sealing: remove a record of %q: %w", customer, err)
			}
			return nil
		}
	}
}

// CanRemove returns the error that keeps RemoveRecord from removing record
// now, such as ErrNoKey, ErrOldKey or ErrNoRoom, and changes nothing.
func (k *Keyring) CanRemove(ctx context.Context, customer eventlog.CustomerID, record string) error {
	_, _, err := k.without(ctx, customer, record)
	return err
}

// without returns customer's wrapped key as it is, and as it is once record
// is removed: nil when it is already.
func (k *Keyring) without(ctx context.Context, customer eventlog.CustomerID, record string) (was, next []byte, err error) {
	keys, was, err := k.dataKeys(ctx, customer, false /* create */)
	if err != nil {
		return nil, nil, err
	}
	defer keys.clear()
	if keys.whole != nil {
		return nil, nil, ErrOldKey
	}
	if !keys.remove(record) {
		return was, nil, nil
	}
	if next, err = k.wrap(customer, keys); err != nil {
		return nil, nil, err
	}
	if len(next) > maxWrappedKey {
		return nil, nil, ErrNoRoom
	}
	return was, next, nil
}

// RemovedRecord returns the record that e, a RecordRemovedType event, names.
func RemovedRecord(e eventlog.Event) (string, error) {
	var d struct {
		Record string `json:"record"`
	}
	if err := json.Unmarshal(e.Data, &d); err != nil || e.Type != RecordRemovedType || d.Record == "" {
		return "", fmt.Errorf("sealing: event %d names no removed record", e.Seq)
	}
	return d.Record, nil
}

// Mark is a customer's stored key as told from every other, by a hash.
type Mark [sha256.Size]byte

// Mark returns the mark of the key stored for customer now. While it stays
// the same, so does what StillOpen says of a record.
func (k *Keyring) Mark(ctx context.Context, customer eventlog.CustomerID) (Mark, error) {
	wrapped, err := k.store.Get(ctx, customer)
	if err != nil {
		return Mark{}, fmt.Errorf("sealing: key for %q: %w", customer, err)
	}
	return sha256.Sum256(wrapped), nil
}

// StillOpen returns those of records that customer's key still opens, though
// they are to be removed; none for a customer whose key was destroyed.
func (k *Keyring) StillOpen(ctx context.Context, customer eventlog.CustomerID, records []string) ([]string, error) {
	keys, _, err := k.dataKeys(ctx, customer, false /* create */)
	if errors.Is(err, ErrKeyDestroyed) || errors.Is(err, ErrNoKey) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer keys.clear()
	var open []string
	for _, r := range records {
		if keys.whole != nil || keys.cover(pathOf(r)) >= 0 {
			open = append(open, r)
		}
	}
	return open, nil
}
