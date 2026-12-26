package sealing

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"testing"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
)

const (
	alice eventlog.CustomerID = "c-alice"
	bob   eventlog.CustomerID = "c-bob"
)

// testMaster generates a master key in a temp dir.
func testMaster(t *testing.T) *MasterKey {
	t.Helper()
	m, err := GenerateMasterKey(filepath.Join(t.TempDir(), "master.key"))
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func newTestKeyring(t *testing.T) (*Keyring, *MemoryKeyStore) {
	t.Helper()
	store := NewMemoryKeyStore()
	return NewKeyring(testMaster(t), store), store
}

func mustEncrypt(t *testing.T, k *Keyring, c eventlog.CustomerID, plaintext, binding string) []byte {
	t.Helper()
	sealed, err := k.Encrypt(t.Context(), c, "r", []byte(plaintext), []byte(binding))
	if err != nil {
		t.Fatalf("encrypt for %s: %v", c, err)
	}
	return sealed
}

func TestEncryptDecryptRoundTrip(t *testing.T) {
	k, _ := newTestKeyring(t)
	cases := []struct{ name, plaintext, binding string }{
		{"empty plaintext", "", "ev-1/data.prompt"},
		{"empty binding", "secret", ""},
		{"text", "the customer's API notes", "ev-1/data.prompt"},
		{"binary", "\x00\xff\x10 binary \x00", "ev-2/data.blob"},
		{"large", string(bytes.Repeat([]byte("x"), 64<<10)), "ev-3/data.output"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sealed := mustEncrypt(t, k, alice, tc.plaintext, tc.binding)
			if want := 1 + nonceSize + len(tc.plaintext) + tagSize; len(sealed) != want {
				t.Errorf("sealed is %d bytes, want %d", len(sealed), want)
			}
			if sealed[0] != sealedByRecord {
				t.Errorf("version byte is %d, want %d", sealed[0], sealedByRecord)
			}
			if len(tc.plaintext) >= 4 && bytes.Contains(sealed, []byte(tc.plaintext)) {
				t.Error("plaintext appears in the sealed bytes")
			}
			got, err := k.Decrypt(t.Context(), alice, "r", sealed, []byte(tc.binding))
			if err != nil {
				t.Fatalf("decrypt: %v", err)
			}
			if !bytes.Equal(got, []byte(tc.plaintext)) {
				t.Errorf("decrypt gave %q, want %q", got, tc.plaintext)
			}
		})
	}
}

func TestEncryptingTheSamePlaintextTwiceDiffers(t *testing.T) {
	k, _ := newTestKeyring(t)
	a := mustEncrypt(t, k, alice, "same", "ev-1/f")
	b := mustEncrypt(t, k, alice, "same", "ev-1/f")
	if bytes.Equal(a, b) {
		t.Fatal("two encryptions of the same plaintext are equal")
	}
	if bytes.Equal(a[1:1+nonceSize], b[1:1+nonceSize]) {
		t.Fatal("two encryptions reused a nonce")
	}
}

func TestFirstEncryptCreatesTheCustomerKeyOnce(t *testing.T) {
	k, store := newTestKeyring(t)
	ctx := context.Background()
	if _, err := store.Get(ctx, alice); !errors.Is(err, ErrNoKey) {
		t.Fatalf("before any encryption: err = %v, want ErrNoKey", err)
	}
	first := mustEncrypt(t, k, alice, "one", "f")
	wrapped, err := store.Get(ctx, alice)
	if err != nil {
		t.Fatalf("after the first encryption: %v", err)
	}
	mustEncrypt(t, k, alice, "two", "f")
	again, err := store.Get(ctx, alice)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(wrapped, again) {
		t.Fatal("the second encryption replaced the customer's key")
	}
	if _, err := k.Decrypt(ctx, alice, "r", first, []byte("f")); err != nil {
		t.Fatalf("first ciphertext after a second encryption: %v", err)
	}
	if _, err := store.Get(ctx, bob); !errors.Is(err, ErrNoKey) {
		t.Fatalf("another customer got a key: err = %v", err)
	}
}

func TestDecryptWithTheWrongCustomerFails(t *testing.T) {
	k, _ := newTestKeyring(t)
	ctx := context.Background()
	sealed := mustEncrypt(t, k, alice, "alice's secret", "ev-1/f")
	mustEncrypt(t, k, bob, "bob's secret", "ev-1/f") // bob has a key of his own

	if _, err := k.Decrypt(ctx, bob, "r", sealed, []byte("ev-1/f")); !errors.Is(err, ErrDecrypt) {
		t.Errorf("bob decrypting alice's field: err = %v, want ErrDecrypt", err)
	}
	if _, err := k.Decrypt(ctx, "c-carol", "r", sealed, []byte("ev-1/f")); !errors.Is(err, ErrNoKey) {
		t.Errorf("customer with no key: err = %v, want ErrNoKey", err)
	}
}

func TestDecryptWithAMovedBindingFails(t *testing.T) {
	k, _ := newTestKeyring(t)
	sealed := mustEncrypt(t, k, alice, "secret", "ev-1/data.prompt")
	for _, binding := range []string{"ev-2/data.prompt", "ev-1/data.output", "", "ev-1/data.prompt\x00"} {
		t.Run(fmt.Sprintf("%q", binding), func(t *testing.T) {
			_, err := k.Decrypt(context.Background(), alice, "r", sealed, []byte(binding))
			if !errors.Is(err, ErrDecrypt) {
				t.Fatalf("err = %v, want ErrDecrypt", err)
			}
		})
	}
}

func TestDecryptRejectsTamperedCiphertext(t *testing.T) {
	k, _ := newTestKeyring(t)
	ctx := context.Background()
	sealed := mustEncrypt(t, k, alice, "secret field", "b")

	for i := range sealed {
		changed := bytes.Clone(sealed)
		changed[i] ^= 0x01
		if _, err := k.Decrypt(ctx, alice, "r", changed, []byte("b")); !errors.Is(err, ErrDecrypt) {
			t.Errorf("byte %d flipped (%s): err = %v, want ErrDecrypt", i, part(i, len(sealed)), err)
		}
	}
	for _, n := range []int{0, 1, 1 + nonceSize, 1 + nonceSize + tagSize - 1, len(sealed) - 1} {
		if _, err := k.Decrypt(ctx, alice, "r", sealed[:n], []byte("b")); !errors.Is(err, ErrDecrypt) {
			t.Errorf("truncated to %d bytes: err = %v, want ErrDecrypt", n, err)
		}
	}
	if _, err := k.Decrypt(ctx, alice, "r", append(bytes.Clone(sealed), 0), []byte("b")); !errors.Is(err, ErrDecrypt) {
		t.Errorf("extra byte: err = %v, want ErrDecrypt", err)
	}
}

func part(i, n int) string {
	switch {
	case i == 0:
		return "version"
	case i <= nonceSize:
		return "nonce"
	case i >= n-tagSize:
		return "tag"
	}
	return "body"
}

func TestWrappedKeyMovedToAnotherCustomerDoesNotUnwrap(t *testing.T) {
	k, store := newTestKeyring(t)
	ctx := context.Background()
	sealed := mustEncrypt(t, k, alice, "secret", "f")
	wrapped, err := store.Get(ctx, alice)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Put(ctx, bob, wrapped); err != nil {
		t.Fatal(err)
	}
	if _, err := k.Decrypt(ctx, bob, "r", sealed, []byte("f")); !errors.Is(err, ErrKeyUnwrap) {
		t.Errorf("decrypt with alice's key filed under bob: err = %v, want ErrKeyUnwrap", err)
	}
	if _, err := k.Encrypt(ctx, bob, "r", []byte("x"), []byte("f")); !errors.Is(err, ErrKeyUnwrap) {
		t.Errorf("encrypt with alice's key filed under bob: err = %v, want ErrKeyUnwrap", err)
	}
}

func TestTamperedWrappedKeyDoesNotUnwrap(t *testing.T) {
	ctx := context.Background()
	master := testMaster(t)
	src := NewMemoryKeyStore()
	sealed := mustEncrypt(t, NewKeyring(master, src), alice, "secret", "f")
	wrapped, err := src.Get(ctx, alice)
	if err != nil {
		t.Fatal(err)
	}
	for i := range wrapped {
		changed := bytes.Clone(wrapped)
		changed[i] ^= 0x01
		store := NewMemoryKeyStore()
		if err := store.Put(ctx, alice, changed); err != nil {
			t.Fatal(err)
		}
		if _, err := NewKeyring(master, store).Decrypt(ctx, alice, "r", sealed, []byte("f")); !errors.Is(err, ErrKeyUnwrap) {
			t.Errorf("wrapped key byte %d flipped: err = %v, want ErrKeyUnwrap", i, err)
		}
	}
}

func TestWrongMasterKeyCannotUnwrap(t *testing.T) {
	ctx := context.Background()
	store := NewMemoryKeyStore()
	sealed := mustEncrypt(t, NewKeyring(testMaster(t), store), alice, "secret", "f")
	wrapped, err := store.Get(ctx, alice)
	if err != nil {
		t.Fatal(err)
	}

	other := NewKeyring(testMaster(t), store)
	if _, err := other.Decrypt(ctx, alice, "r", sealed, []byte("f")); !errors.Is(err, ErrKeyUnwrap) {
		t.Errorf("decrypt: err = %v, want ErrKeyUnwrap", err)
	}
	if _, err := other.Encrypt(ctx, alice, "r", []byte("x"), []byte("f")); !errors.Is(err, ErrKeyUnwrap) {
		t.Errorf("encrypt: err = %v, want ErrKeyUnwrap", err)
	}
	after, err := store.Get(ctx, alice)
	if err != nil || !bytes.Equal(after, wrapped) {
		t.Errorf("the wrong master key changed the stored key (err %v)", err)
	}
}

func TestEncryptRefusesAnEmptyCustomer(t *testing.T) {
	k, _ := newTestKeyring(t)
	if _, err := k.Encrypt(context.Background(), "", "r", []byte("x"), nil); !errors.Is(err, ErrNoCustomer) {
		t.Fatalf("encrypt: err = %v, want ErrNoCustomer", err)
	}
	if _, err := k.Decrypt(context.Background(), "", "r", []byte("x"), nil); !errors.Is(err, ErrNoCustomer) {
		t.Fatalf("decrypt: err = %v, want ErrNoCustomer", err)
	}
}

func TestConcurrentFirstEncryptionsShareOneKey(t *testing.T) {
	k, _ := newTestKeyring(t)
	const n = 16
	sealed := make([][]byte, n)
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			sealed[i], errs[i] = k.Encrypt(context.Background(), alice, "r", []byte{byte(i)}, []byte("f"))
		})
	}
	wg.Wait()
	for i := range n {
		if errs[i] != nil {
			t.Fatalf("encryption %d: %v", i, errs[i])
		}
		got, err := k.Decrypt(context.Background(), alice, "r", sealed[i], []byte("f"))
		if err != nil || !bytes.Equal(got, []byte{byte(i)}) {
			t.Fatalf("encryption %d does not decrypt with the stored key: %v", i, err)
		}
	}
}

// TestEnsureKeyMakesTheCustomerKeyOnce checks EnsureKey: it makes a key for
// a customer that has none, keeps the one it has, and gives none to a
// customer whose key was destroyed.
func TestEnsureKeyMakesTheCustomerKeyOnce(t *testing.T) {
	k, store := newTestKeyring(t)
	if err := k.EnsureKey(t.Context(), alice); err != nil {
		t.Fatal(err)
	}
	first, err := store.Get(t.Context(), alice)
	if err != nil {
		t.Fatalf("no key was stored: %v", err)
	}
	sealed := mustEncrypt(t, k, alice, "secret", "b")
	if err := k.EnsureKey(t.Context(), alice); err != nil {
		t.Fatal(err)
	}
	again, err := store.Get(t.Context(), alice)
	if err != nil || !bytes.Equal(first, again) {
		t.Errorf("a second EnsureKey changed the key: %v", err)
	}
	if _, err := k.Decrypt(t.Context(), alice, "r", sealed, []byte("b")); err != nil {
		t.Errorf("a field sealed before the second EnsureKey does not open: %v", err)
	}
	if err := k.DestroyKey(t.Context(), bob); err != nil {
		t.Fatal(err)
	}
	if err := k.EnsureKey(t.Context(), bob); !errors.Is(err, ErrKeyDestroyed) {
		t.Errorf("EnsureKey after DestroyKey = %v, want ErrKeyDestroyed", err)
	}
	if err := k.EnsureKey(t.Context(), ""); !errors.Is(err, ErrNoCustomer) {
		t.Errorf("EnsureKey(\"\") = %v, want ErrNoCustomer", err)
	}
}
