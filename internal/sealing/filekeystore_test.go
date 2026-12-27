package sealing

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
)

func openTestFileKeyStore(t *testing.T, dir string) *FileKeyStore {
	t.Helper()
	s, err := OpenFileKeyStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// The file store keeps the MemoryKeyStore's promises: a missing key, a key
// put once and read back as a copy, and a second put refused.
func TestFileKeyStoreGetPut(t *testing.T) {
	ctx := t.Context()
	s := openTestFileKeyStore(t, filepath.Join(t.TempDir(), "keys"))
	if _, err := s.Get(ctx, alice); !errors.Is(err, ErrNoKey) {
		t.Fatalf("get missing: err = %v, want ErrNoKey", err)
	}
	in := []byte("wrapped")
	if err := s.Put(ctx, alice, in); err != nil {
		t.Fatal(err)
	}
	in[0] = 'X'
	got, err := s.Get(ctx, alice)
	if err != nil || string(got) != "wrapped" {
		t.Fatalf("get = %q, %v", got, err)
	}
	if err := s.Put(ctx, alice, []byte("other")); !errors.Is(err, ErrKeyExists) {
		t.Fatalf("second put: err = %v, want ErrKeyExists", err)
	}
	if _, err := s.Get(ctx, bob); !errors.Is(err, ErrNoKey) {
		t.Fatalf("another customer: err = %v, want ErrNoKey", err)
	}
}

// A key outlives the store that wrote it, so a restarted broker still opens
// what it sealed before.
func TestFileKeyStoreKeepsKeysAcrossReopen(t *testing.T) {
	ctx := t.Context()
	dir := filepath.Join(t.TempDir(), "keys")
	m := testMaster(t)
	k := NewKeyring(m, openTestFileKeyStore(t, dir))
	sealed := mustEncrypt(t, k, alice, "the plan", "evt_1/question")

	again := NewKeyring(m, openTestFileKeyStore(t, dir))
	got, err := again.Decrypt(ctx, alice, "r", sealed, []byte("evt_1/question"))
	if err != nil || string(got) != "the plan" {
		t.Fatalf("decrypt after reopen = %q, %v", got, err)
	}
}

// Destroy deletes the key file and leaves a tombstone that outlives the
// store, so a destroyed customer is never given a new key; destroying a
// customer with no key leaves the tombstone too.
func TestFileKeyStoreDestroy(t *testing.T) {
	ctx := t.Context()
	dir := filepath.Join(t.TempDir(), "keys")
	s := openTestFileKeyStore(t, dir)
	if err := s.Put(ctx, alice, []byte("wrapped")); err != nil {
		t.Fatal(err)
	}
	for _, c := range []eventlog.CustomerID{alice, bob} {
		if err := s.Destroy(ctx, c); err != nil {
			t.Fatalf("destroy %s: %v", c, err)
		}
	}
	if err := s.Destroy(ctx, alice); err != nil {
		t.Fatalf("destroy again: %v", err)
	}
	reopened := openTestFileKeyStore(t, dir)
	for _, st := range []*FileKeyStore{s, reopened} {
		for _, c := range []eventlog.CustomerID{alice, bob} {
			if _, err := st.Get(ctx, c); !errors.Is(err, ErrKeyDestroyed) {
				t.Errorf("get %s: err = %v, want ErrKeyDestroyed", c, err)
			}
			if err := st.Put(ctx, c, []byte("new")); !errors.Is(err, ErrKeyDestroyed) {
				t.Errorf("put %s: err = %v, want ErrKeyDestroyed", c, err)
			}
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		info, err := e.Info()
		if err != nil {
			t.Fatal(err)
		}
		if info.Size() != 0 {
			t.Errorf("%s holds %d bytes after every key was destroyed", e.Name(), info.Size())
		}
	}
}

// The directory and every file are its owner's only, the files are named
// so no customer id can reach outside the directory, and a directory others
// may reach is refused.
func TestFileKeyStoreFiles(t *testing.T) {
	ctx := t.Context()
	root := t.TempDir()
	dir := filepath.Join(root, "keys")
	s := openTestFileKeyStore(t, dir)
	if err := s.Put(ctx, "../../escape", []byte("wrapped")); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(dir)
	if err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("dir mode = %v, %v; want 0700", info.Mode().Perm(), err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 1 {
		t.Fatalf("dir holds %d entries, %v; want the one key file", len(entries), err)
	}
	fi, err := entries[0].Info()
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("key file mode = %v, %v; want 0600", fi.Mode().Perm(), err)
	}
	if rootEntries, _ := os.ReadDir(root); len(rootEntries) != 1 {
		t.Errorf("the store wrote outside its directory: %v", rootEntries)
	}

	open := filepath.Join(root, "open")
	if err := os.Mkdir(open, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(open, 0o750); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenFileKeyStore(open); !errors.Is(err, ErrKeyFileMode) {
		t.Errorf("a directory its group may read: err = %v, want ErrKeyFileMode", err)
	}
}

// Two brokers that share one keys folder, as the brokers of a cluster do
// on a volume they all mount, each with its own store and its own lock:
// when both make a customer's first key at once, one link wins, the other
// reads the winner's key, and what either seals the other opens.
func TestFileKeyStoreSharedByTwoBrokers(t *testing.T) {
	ctx := t.Context()
	dir := filepath.Join(t.TempDir(), "keys")
	m := testMaster(t)
	for round := range 50 {
		customer := eventlog.CustomerID(fmt.Sprintf("customer-%d", round))
		a := NewKeyring(m, openTestFileKeyStore(t, dir))
		b := NewKeyring(m, openTestFileKeyStore(t, dir))
		var sealedA, sealedB []byte
		var errA, errB error
		var wg sync.WaitGroup
		wg.Go(func() { sealedA, errA = a.Encrypt(ctx, customer, "r", []byte("from a"), []byte("evt_a")) })
		wg.Go(func() { sealedB, errB = b.Encrypt(ctx, customer, "r", []byte("from b"), []byte("evt_b")) })
		wg.Wait()
		if errA != nil || errB != nil {
			t.Fatalf("round %d: encrypt: %v, %v", round, errA, errB)
		}
		if got, err := b.Decrypt(ctx, customer, "r", sealedA, []byte("evt_a")); err != nil || string(got) != "from a" {
			t.Fatalf("round %d: b opens a's field: %q, %v", round, got, err)
		}
		if got, err := a.Decrypt(ctx, customer, "r", sealedB, []byte("evt_b")); err != nil || string(got) != "from b" {
			t.Fatalf("round %d: a opens b's field: %q, %v", round, got, err)
		}
	}
	// One key file per customer, and no temporary file left behind.
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 50 {
		names := make([]string, 0, len(entries))
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Fatalf("the folder holds %d entries, want 50 key files: %v", len(entries), names)
	}
}

// leave writes what a store that stopped halfway leaves: a temporary file of
// customer's, last changed age ago.
func leave(t *testing.T, s *FileKeyStore, customer eventlog.CustomerID, age time.Duration) string {
	t.Helper()
	path, err := s.write(customer, []byte("left"))
	if err != nil {
		t.Fatal(err)
	}
	at := time.Now().Add(-age)
	if err := os.Chtimes(path, at, at); err != nil {
		t.Fatal(err)
	}
	return path
}

func there(t *testing.T, path string) bool {
	t.Helper()
	_, err := os.Lstat(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	return err == nil
}

// Replace and Destroy leave no temporary file of their customer's, and
// another customer's as it is; opening the store deletes only old ones.
func TestFileKeyStoreDeletesLeftovers(t *testing.T) {
	ctx := t.Context()
	dir := filepath.Join(t.TempDir(), "keys")
	s := openTestFileKeyStore(t, dir)
	for name, remove := range map[string]func(eventlog.CustomerID) error{
		"replace": func(c eventlog.CustomerID) error { return s.Replace(ctx, c, []byte("was"), []byte("next")) },
		"destroy": func(c eventlog.CustomerID) error { return s.Destroy(ctx, c) },
	} {
		c := eventlog.CustomerID(name)
		if err := s.Put(ctx, c, []byte("was")); err != nil {
			t.Fatal(err)
		}
		own, other := leave(t, s, c, 0), leave(t, s, bob, 0)
		if err := remove(c); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if there(t, own) || !there(t, other) {
			t.Errorf("%s: the customer's is there: %v, another's: %v", name, there(t, own), there(t, other))
		}
	}
	young, old := leave(t, s, alice, tempFor/2), leave(t, s, alice, 2*tempFor)
	openTestFileKeyStore(t, dir)
	if !there(t, young) || there(t, old) {
		t.Errorf("after opening: the young one is there: %v, the old one: %v", there(t, young), there(t, old))
	}
}

// When one broker destroys a customer's key while another puts or replaces
// it in the same folder, no key file is left, and no other error comes of
// it.
func TestFileKeyStoreDestroyDuringAChange(t *testing.T) {
	ctx := t.Context()
	dir := filepath.Join(t.TempDir(), "keys")
	a, b := openTestFileKeyStore(t, dir), openTestFileKeyStore(t, dir)
	for round := range 400 {
		c := eventlog.CustomerID(fmt.Sprintf("customer-%d", round))
		change := func() error { return a.Put(ctx, c, []byte("next")) }
		if round%2 == 0 {
			if err := a.Put(ctx, c, []byte("was")); err != nil {
				t.Fatal(err)
			}
			change = func() error { return a.Replace(ctx, c, []byte("was"), []byte("next")) }
		}
		var changed, destroyed error
		var wg sync.WaitGroup
		wg.Go(func() { changed = change() })
		wg.Go(func() { destroyed = b.Destroy(ctx, c) })
		wg.Wait()
		if destroyed != nil || changed != nil && !errors.Is(changed, ErrKeyDestroyed) {
			t.Fatalf("round %d: destroy: %v, the change: %v", round, destroyed, changed)
		}
		if keyPath, _ := a.paths(c); there(t, keyPath) {
			t.Fatalf("round %d: the key is there after it was destroyed", round)
		}
	}
}

// A key file that another broker destroyed while this one put it in place is
// deleted again.
func TestFileKeyStorePlacedAfterDestroy(t *testing.T) {
	s := openTestFileKeyStore(t, filepath.Join(t.TempDir(), "keys"))
	if err := s.Put(t.Context(), alice, []byte("wrapped")); err != nil {
		t.Fatal(err)
	}
	keyPath, tombstone := s.paths(alice)
	if err := os.WriteFile(tombstone, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := s.placed(alice); !errors.Is(err, ErrKeyDestroyed) || there(t, keyPath) {
		t.Errorf("placed = %v, and the key is there: %v", err, there(t, keyPath))
	}
}
