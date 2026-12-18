package verify

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
)

// ErrBadKey is returned for a key the agent is told to trust that is not an
// Ed25519 public key under its own id.
var ErrBadKey = errors.New("dispatchyard: not a broker answer key under its own id")

// Key is a broker's answer-signing public key and its id, as the agent's
// configuration pins it.
type Key struct {
	ID        string
	PublicKey ed25519.PublicKey
}

// ParseKey returns the key with id and the public key in standard base64,
// as a configuration file holds them. It does not check that id is the
// key's; NewKeys does.
func ParseKey(id, publicKey string) (Key, error) {
	raw, err := base64.StdEncoding.Strict().DecodeString(publicKey)
	if err != nil {
		return Key{}, fmt.Errorf("%w: key %q is not standard base64", ErrBadKey, id)
	}
	return Key{ID: id, PublicKey: raw}, nil
}

// KeyID returns the id of pub: "ak_" and the first 12 bytes of the SHA-256
// hash of its raw bytes, in lower-case hex.
func KeyID(pub ed25519.PublicKey) string {
	sum := sha256.Sum256(pub)
	return "ak_" + hex.EncodeToString(sum[:12])
}

// Keys is the set of broker keys an agent trusts, by id. The zero value
// trusts none.
type Keys struct {
	keys map[string]ed25519.PublicKey
}

// NewKeys returns the set trusting keys. It recomputes each key's id and
// refuses a key that is not 32 bytes or whose id is not its own
// (ErrBadKey), so an id can never name another key. It keeps copies.
func NewKeys(keys ...Key) (*Keys, error) {
	k := &Keys{keys: make(map[string]ed25519.PublicKey, len(keys))}
	for _, key := range keys {
		if len(key.PublicKey) != ed25519.PublicKeySize {
			return nil, fmt.Errorf("%w: key %q is %d bytes, want %d", ErrBadKey, key.ID,
				len(key.PublicKey), ed25519.PublicKeySize)
		}
		if KeyID(key.PublicKey) != key.ID {
			return nil, fmt.Errorf("%w: %q is not the id of its key", ErrBadKey, key.ID)
		}
		k.keys[key.ID] = append(ed25519.PublicKey(nil), key.PublicKey...)
	}
	return k, nil
}

// Len returns how many keys the set trusts.
func (k *Keys) Len() int {
	if k == nil {
		return 0
	}
	return len(k.keys)
}

func (k *Keys) lookup(id string) (ed25519.PublicKey, bool) {
	if k == nil {
		return nil, false
	}
	pub, ok := k.keys[id]
	return pub, ok
}
