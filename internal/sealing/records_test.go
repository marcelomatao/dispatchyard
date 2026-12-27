package sealing

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"testing"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
)

// A removed record opens no more and takes nothing new, however often it is
// removed, while every other record still opens, also those sealed later. So
// it goes on in a file store, and after a move to another broker.
func TestRemoveRecord(t *testing.T) {
	master, err := GenerateMasterKey(filepath.Join(t.TempDir(), "k"))
	if err != nil {
		t.Fatal(err)
	}
	files, err := OpenFileKeyStore(filepath.Join(t.TempDir(), "keys"))
	if err != nil {
		t.Fatal(err)
	}
	for name, store := range map[string]KeyStore{"memory": NewMemoryKeyStore(), "files": files} {
		k := NewKeyring(master, store)
		sealed := map[string][]byte{}
		seal := func(n int) {
			t.Helper()
			for range n {
				r := fmt.Sprintf("blk_%d", len(sealed))
				b, err := k.Encrypt(t.Context(), "acme", r, []byte(r), []byte("q"))
				if err != nil {
					t.Fatal(err)
				}
				sealed[r] = b
			}
		}
		seal(60)
		gone := []string{"blk_3", "blk_4", "blk_59", "blk_never"}
		if open, err := k.StillOpen(t.Context(), "acme", gone); err != nil || !slices.Equal(open, gone) {
			t.Errorf("%s: before, %v are open, %v", name, open, err)
		}
		for _, r := range append(gone, "blk_3") {
			if err := k.RemoveRecord(t.Context(), "acme", r); err != nil {
				t.Fatalf("%s: remove %s: %v", name, r, err)
			}
		}
		if open, err := k.StillOpen(t.Context(), "acme", append(gone, "blk_5")); err != nil || !slices.Equal(open, []string{"blk_5"}) {
			t.Errorf("%s: after, %v are open, %v", name, open, err)
		}
		seal(20)
		check := func(where string, k *Keyring) {
			t.Helper()
			for r, b := range sealed {
				got, err := k.Decrypt(t.Context(), "acme", r, b, []byte("q"))
				if slices.Contains(gone, r) {
					if !errors.Is(err, ErrRecordRemoved) || !errors.Is(err, ErrKeyDestroyed) {
						t.Errorf("%s: %s, removed: %q, %v", where, r, got, err)
					}
				} else if err != nil || string(got) != r {
					t.Errorf("%s: %s: %q, %v", where, r, got, err)
				}
			}
			if _, err := k.Encrypt(t.Context(), "acme", "blk_3", []byte("x"), nil); !errors.Is(err, ErrRecordRemoved) {
				t.Errorf("%s: sealed for a removed record: %v", where, err)
			}
		}
		check(name, k)
		if _, err := k.Decrypt(t.Context(), "acme", "blk_1", sealed["blk_2"], []byte("q")); !errors.Is(err, ErrDecrypt) {
			t.Errorf("%s: a field opened as another record's: %v", name, err)
		}
		transfer, err := GenerateMasterKey(filepath.Join(t.TempDir(), "t"))
		if err != nil {
			t.Fatal(err)
		}
		moved, err := k.SealForMove(t.Context(), "acme", transfer, nil)
		if err != nil {
			t.Fatal(err)
		}
		to := NewKeyring(transfer, NewMemoryKeyStore())
		if err := to.TakeMoved(t.Context(), "acme", transfer, nil, moved); err != nil {
			t.Fatal(err)
		}
		check(name+", moved", to)
		if err := k.RemoveRecord(t.Context(), "acme", "blk_7"); err != nil {
			t.Fatal(err)
		}
		if err := k.TakeMoved(t.Context(), "acme", transfer, nil, moved); !errors.Is(err, ErrKeyExists) {
			t.Errorf("%s: an old move brought a removed record back: %v", name, err)
		}
	}
}

// No kept node is above a removed leaf, and the nodes kept grow by no more
// than one for each bit of a path.
func TestRemovedLeavesAreUncovered(t *testing.T) {
	k := dataKeys{nodes: make([]node, 1)}
	const n = 200
	for i := range n {
		if r := fmt.Sprint(i); !k.remove(r) || k.remove(r) {
			t.Fatalf("remove %d", i)
		}
	}
	if len(k.nodes) > n*depth {
		t.Errorf("%d nodes are kept after %d removals", len(k.nodes), n)
	}
	for i := range 2 * n {
		covers := 0
		for _, nd := range k.nodes {
			if pathOf(fmt.Sprint(i))&prefix(nd.bits) == nd.path {
				covers++
			}
		}
		if i < n && covers != 0 || i >= n && covers != 1 {
			t.Fatalf("record %d is under %d kept nodes", i, covers)
		}
	}
}

// A key made before records had their own still opens what it sealed, and
// cannot lose one record.
func TestAWholeKeyStillOpens(t *testing.T) {
	master, err := GenerateMasterKey(filepath.Join(t.TempDir(), "k"))
	if err != nil {
		t.Fatal(err)
	}
	store := NewMemoryKeyStore()
	k := NewKeyring(master, store)
	whole := make([]byte, KeySize)
	whole[0] = 7
	wrapped, err := seal(master.key[:], 1, whole, keyAD("acme"))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Put(t.Context(), "acme", wrapped); err != nil {
		t.Fatal(err)
	}
	old, err := seal(whole, 1, []byte("x"), additionalData([]byte(purposeField), []byte("acme"), []byte("b")))
	if err != nil {
		t.Fatal(err)
	}
	if got, err := k.Decrypt(t.Context(), "acme", "any", old, []byte("b")); err != nil || string(got) != "x" {
		t.Errorf("an old field: %q, %v", got, err)
	}
	if b, err := k.Encrypt(t.Context(), "acme", "any", []byte("y"), nil); err != nil || b[0] != sealedVersion {
		t.Errorf("a new field: %v, %v", b, err)
	}
	if err := errors.Join(k.CanRemove(t.Context(), "acme", "any"), k.RemoveRecord(t.Context(), "acme", "any")); !errors.Is(err, ErrOldKey) {
		t.Errorf("remove a record: %v", err)
	}
	if open, err := k.StillOpen(t.Context(), "acme", []string{"any"}); err != nil || len(open) != 1 {
		t.Errorf("StillOpen = %v, %v", open, err)
	}
}

// CanRemove says what RemoveRecord would, and changes nothing: a customer
// with no key gets none, and a key with no room for one more removal stays.
func TestCanRemove(t *testing.T) {
	master, err := GenerateMasterKey(filepath.Join(t.TempDir(), "k"))
	if err != nil {
		t.Fatal(err)
	}
	store := NewMemoryKeyStore()
	k := NewKeyring(master, store)
	refused := func(c eventlog.CustomerID, want error) {
		t.Helper()
		before, _ := store.Get(t.Context(), c)
		for what, remove := range map[string]func(context.Context, eventlog.CustomerID, string) error{"CanRemove": k.CanRemove, "RemoveRecord": k.RemoveRecord} {
			if err := remove(t.Context(), c, "blk_1"); !errors.Is(err, want) {
				t.Errorf("%s of %s: %v, want %v", what, c, err, want)
			}
		}
		if after, _ := store.Get(t.Context(), c); !bytes.Equal(before, after) {
			t.Errorf("the key of %s changed", c)
		}
	}
	refused("nokey", ErrNoKey)
	full := dataKeys{nodes: make([]node, maxWrappedKey/nodeSize-1)}
	wrapped, err := k.wrap("full", full)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Put(t.Context(), "full", wrapped); err != nil {
		t.Fatal(err)
	}
	refused("full", ErrNoRoom)
	if err := k.EnsureKey(t.Context(), "acme"); err != nil {
		t.Fatal(err)
	}
	before, berr := k.Mark(t.Context(), "acme")
	if err := errors.Join(berr, k.CanRemove(t.Context(), "acme", "blk_1")); err != nil {
		t.Error(err)
	}
	if after, err := k.Mark(t.Context(), "acme"); err != nil || before != after {
		t.Errorf("CanRemove changed the key: %v", err)
	}
	if err := k.RemoveRecord(t.Context(), "acme", "blk_1"); err != nil {
		t.Error(err)
	}
	if after, err := k.Mark(t.Context(), "acme"); err != nil || before == after {
		t.Errorf("RemoveRecord left the key: %v", err)
	}
}

// Replace takes the place of the key it names and of no other.
func TestReplace(t *testing.T) {
	files, err := OpenFileKeyStore(filepath.Join(t.TempDir(), "keys"))
	if err != nil {
		t.Fatal(err)
	}
	for name, s := range map[string]KeyStore{"memory": NewMemoryKeyStore(), "files": files} {
		if err := s.Put(t.Context(), "acme", []byte("one")); err != nil {
			t.Fatal(err)
		}
		if err := s.Replace(t.Context(), "acme", []byte("two"), []byte("x")); !errors.Is(err, ErrKeyChanged) {
			t.Errorf("%s: over another key: %v", name, err)
		}
		if err := s.Replace(t.Context(), "acme", []byte("one"), []byte("two")); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		if got, err := s.Get(t.Context(), "acme"); err != nil || string(got) != "two" {
			t.Errorf("%s: %q, %v", name, got, err)
		}
		if err := s.Destroy(t.Context(), "acme"); err != nil {
			t.Fatal(err)
		}
		if err := s.Replace(t.Context(), "acme", []byte("two"), []byte("x")); !errors.Is(err, ErrKeyDestroyed) {
			t.Errorf("%s: after Destroy: %v", name, err)
		}
	}
}

// RemovedRecord reads the event that records a removal and no other.
func TestRemovedRecord(t *testing.T) {
	e := eventlog.Event{Type: RecordRemovedType, Data: []byte(`{"record":"blk_1"}`)}
	if r, err := RemovedRecord(e); err != nil || r != "blk_1" {
		t.Errorf("RemovedRecord = %q, %v", r, err)
	}
	other, none := e, e
	other.Type, none.Data = KeyDestroyedType, []byte(`{}`)
	for _, e := range []eventlog.Event{other, none, {Type: RecordRemovedType}} {
		if r, err := RemovedRecord(e); err == nil {
			t.Errorf("RemovedRecord of %s %s = %q", e.Type, e.Data, r)
		}
	}
}
