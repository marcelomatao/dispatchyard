package verify

import (
	"crypto/ed25519"
	"errors"
	"testing"
)

// Each key case is accepted or refused as the fixtures say.
func TestNewKeysOnTheFixtures(t *testing.T) {
	for _, c := range readFixtures(t).KeyCases {
		t.Run(c.Name, func(t *testing.T) {
			got := "accept"
			if _, err := keysOf([]fixtureKey{c.Key}); err != nil {
				if !errors.Is(err, ErrBadKey) {
					t.Errorf("refused with %v, not ErrBadKey", err)
				}
				got = "refused"
			}
			if got != c.Verdict {
				t.Errorf("got %s, the fixture says %s", got, c.Verdict)
			}
		})
	}
}

// The fixtures' test keys are listed under their own ids.
func TestKeyIDOfTheTestKeys(t *testing.T) {
	for _, k := range readFixtures(t).Keys {
		key, err := ParseKey(k.ID, k.PublicKey)
		if err != nil {
			t.Fatal(err)
		}
		if got := KeyID(key.PublicKey); got != k.ID {
			t.Errorf("KeyID = %s, want %s", got, k.ID)
		}
	}
}

// NewKeys keeps its own copy, so changing the caller's key changes nothing.
func TestNewKeysCopies(t *testing.T) {
	pub, _, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	ks, err := NewKeys(Key{ID: KeyID(pub), PublicKey: pub})
	if err != nil {
		t.Fatal(err)
	}
	id := KeyID(pub)
	pub[0] ^= 1
	if got, _ := ks.lookup(id); got[0] == pub[0] {
		t.Error("the set shares the caller's key bytes")
	}
	if (*Keys)(nil).Len() != 0 || ks.Len() != 1 {
		t.Errorf("Len: nil %d, set %d", (*Keys)(nil).Len(), ks.Len())
	}
}
