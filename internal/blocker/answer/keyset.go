package answer

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
)

// Limits of a published key set: a broker publishes the key it signs with
// and, while clients move to a new one, the keys before it.
const (
	// MaxPublishedKeys is the most keys one key set may hold.
	MaxPublishedKeys = 16
	// MaxKeySetSize is the largest key set document, in bytes.
	MaxKeySetSize = 16 << 10
)

// keyAlg is the one algorithm a published key may name.
const keyAlg = "Ed25519"

// keySet is the key set document; see SPEC.md.
type keySet struct {
	Keys []publishedKey `json:"keys"`
}

type publishedKey struct {
	KeyID     string `json:"key_id"`
	Alg       string `json:"alg"`
	PublicKey string `json:"public_key"`
}

// MarshalKeySet returns the key set document that publishes keys, in that
// order, as SPEC.md describes it, for clients to trust. It refuses no keys,
// more than MaxPublishedKeys, and a key NewKeys would refuse.
func MarshalKeySet(keys ...PublicKey) ([]byte, error) {
	if len(keys) == 0 || len(keys) > MaxPublishedKeys {
		return nil, invalidf("a key set holds 1 to %d keys", MaxPublishedKeys)
	}
	if _, err := NewKeys(keys...); err != nil {
		return nil, err
	}
	doc := keySet{Keys: make([]publishedKey, 0, len(keys))}
	for _, k := range keys {
		doc.Keys = append(doc.Keys, publishedKey{
			KeyID: k.ID, Alg: keyAlg, PublicKey: base64.RawURLEncoding.EncodeToString(k.Key),
		})
	}
	return json.Marshal(doc)
}

// ParseKeySet returns the keys a key set document publishes, to check
// answers with. It accepts only the exact form SPEC.md describes: at most
// MaxKeySetSize bytes of one JSON object with no other fields, 1 to
// MaxPublishedKeys keys, each Ed25519 in unpadded base64url, under the id
// KeyIDOf gives it, each id once. Anything else matches ErrInvalid.
func ParseKeySet(doc []byte) (*Keys, error) {
	if len(doc) > MaxKeySetSize {
		return nil, invalidf("the key set is over %d bytes", MaxKeySetSize)
	}
	dec := json.NewDecoder(bytes.NewReader(doc))
	dec.DisallowUnknownFields()
	var set keySet
	if err := dec.Decode(&set); err != nil {
		return nil, invalidf("the key set is not the published JSON form")
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, invalidf("the key set is followed by more data")
	}
	if len(set.Keys) == 0 || len(set.Keys) > MaxPublishedKeys {
		return nil, invalidf("a key set holds 1 to %d keys", MaxPublishedKeys)
	}
	keys := make([]PublicKey, 0, len(set.Keys))
	seen := make(map[string]bool, len(set.Keys))
	for _, k := range set.Keys {
		raw, err := base64.RawURLEncoding.Strict().DecodeString(k.PublicKey)
		switch {
		case k.Alg != keyAlg:
			return nil, invalidf("key %q is not %s", k.KeyID, keyAlg)
		case err != nil || len(raw) != ed25519.PublicKeySize:
			return nil, invalidf("key %q is not %d bytes in unpadded base64url", k.KeyID, ed25519.PublicKeySize)
		case seen[k.KeyID]:
			return nil, invalidf("key %q is in the key set twice", k.KeyID)
		}
		seen[k.KeyID] = true
		keys = append(keys, PublicKey{ID: k.KeyID, Key: raw})
	}
	return NewKeys(keys...)
}
