package sealing

import (
	"errors"
	"path/filepath"
	"testing"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
)

// A moved key opens with the transfer key and the binding it was sealed
// with, for its own customer, and never takes the place of another.
func TestTakeMoved(t *testing.T) {
	newMaster := func() *MasterKey {
		t.Helper()
		m, err := GenerateMasterKey(filepath.Join(t.TempDir(), "k"))
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	from, transfer := NewKeyring(newMaster(), NewMemoryKeyStore()), newMaster()
	field, err := from.Encrypt(t.Context(), "acme", "r", []byte("x"), nil)
	if err != nil {
		t.Fatal(err)
	}
	moved, err := from.SealForMove(t.Context(), "acme", transfer, []byte("b"))
	if err != nil {
		t.Fatal(err)
	}
	to := NewKeyring(newMaster(), NewMemoryKeyStore())
	for name, err := range map[string]error{
		"another customer":     to.TakeMoved(t.Context(), "globex", transfer, []byte("b"), moved),
		"another binding":      to.TakeMoved(t.Context(), "acme", transfer, []byte("c"), moved),
		"another transfer key": to.TakeMoved(t.Context(), "acme", newMaster(), []byte("b"), moved),
		"a wrapped key":        to.TakeMoved(t.Context(), "acme", transfer, nil, field),
	} {
		if !errors.Is(err, ErrMove) {
			t.Errorf("%s: %v, want ErrMove", name, err)
		}
	}
	if err := to.TakeMoved(t.Context(), "", transfer, []byte("b"), moved); !errors.Is(err, ErrNoCustomer) {
		t.Errorf("no customer: %v", err)
	}
	for range 2 {
		if err := to.TakeMoved(t.Context(), "acme", transfer, []byte("b"), moved); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := to.Decrypt(t.Context(), "acme", "r", field, nil); err != nil || string(got) != "x" {
		t.Errorf("the field there: %q, %v", got, err)
	}
	other := NewKeyring(newMaster(), NewMemoryKeyStore())
	if err := other.EnsureKey(t.Context(), "acme"); err != nil {
		t.Fatal(err)
	}
	if err := other.TakeMoved(t.Context(), "acme", transfer, []byte("b"), moved); !errors.Is(err, ErrKeyExists) {
		t.Errorf("over another key: %v", err)
	}
	if err := other.DestroyKey(t.Context(), "acme"); err != nil {
		t.Fatal(err)
	}
	if err := other.TakeMoved(t.Context(), "acme", transfer, []byte("b"), moved); !errors.Is(err, ErrKeyDestroyed) {
		t.Errorf("over a destroyed key: %v", err)
	}
}

// HasKey tells a customer who never had a key from one who has it or had it
// destroyed, and HasField an event with a sealed field from others.
func TestHasKeyAndHasField(t *testing.T) {
	k := NewKeyring(testMaster(t), NewMemoryKeyStore())
	has := func(want bool, when string) {
		t.Helper()
		if got, err := k.HasKey(t.Context(), "acme"); err != nil || got != want {
			t.Errorf("%s: %v, %v", when, got, err)
		}
	}
	has(false, "no key yet")
	if err := k.EnsureKey(t.Context(), "acme"); err != nil {
		t.Fatal(err)
	}
	has(true, "a key")
	if err := k.DestroyKey(t.Context(), "acme"); err != nil {
		t.Fatal(err)
	}
	has(true, "a destroyed key")
	for data, want := range map[string]bool{`{"sealed":"AAEC"}`: true, `{"sealed":""}`: false, `{"id":"x"}`: false, "": false, "[]": false} {
		if got := HasField(eventlog.Event{Data: []byte(data)}); got != want {
			t.Errorf("HasField of %s: %v", data, got)
		}
	}
}
