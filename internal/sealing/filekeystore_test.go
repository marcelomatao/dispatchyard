package sealing

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"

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
