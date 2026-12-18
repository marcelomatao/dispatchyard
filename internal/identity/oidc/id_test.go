package oidc

import (
	"encoding/base64"
	"testing"
)

func TestNewIDIsLongAndRandom(t *testing.T) {
	seen := make(map[string]bool)
	for range 100 {
		id := newID()
		b, err := base64.RawURLEncoding.DecodeString(id)
		if err != nil {
			t.Fatalf("id %q is not base64url: %v", id, err)
		}
		if len(b) < 32 {
			t.Fatalf("id has %d bytes, want at least 32 (256 bits)", len(b))
		}
		if seen[id] {
			t.Fatalf("id %q came twice", id)
		}
		seen[id] = true
	}
}

func TestStoreKeyHidesTheID(t *testing.T) {
	id := newID()
	k := storeKey(id)
	if k == id || len(k) != 64 {
		t.Errorf("storeKey(%q) = %q, want a 64-character hash", id, k)
	}
	if storeKey(id) != k {
		t.Error("storeKey is not stable")
	}
	if storeKey(newID()) == k {
		t.Error("two ids have the same key")
	}
}
