package sealing

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestGenerateThenLoadMasterKey(t *testing.T) {
	path := filepath.Join(t.TempDir(), "master.key")
	gen, err := GenerateMasterKey(path)
	if err != nil {
		t.Fatalf("generate: %v", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Errorf("key file mode is %#o, want 0600", perm)
	}
	if info.Size() != KeySize {
		t.Errorf("key file is %d bytes, want %d", info.Size(), KeySize)
	}
	loaded, err := LoadMasterKey(path)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if loaded.key != gen.key {
		t.Error("loaded key differs from the generated one")
	}
	if gen.key == ([KeySize]byte{}) {
		t.Error("generated key is all zeros")
	}
}

func TestGenerateMasterKeyGivesDifferentKeys(t *testing.T) {
	dir := t.TempDir()
	a, err := GenerateMasterKey(filepath.Join(dir, "a.key"))
	if err != nil {
		t.Fatal(err)
	}
	b, err := GenerateMasterKey(filepath.Join(dir, "b.key"))
	if err != nil {
		t.Fatal(err)
	}
	if a.key == b.key {
		t.Error("two generated master keys are equal")
	}
}

func TestGenerateMasterKeyRefusesToOverwrite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "master.key")
	first, err := GenerateMasterKey(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := GenerateMasterKey(path); !errors.Is(err, fs.ErrExist) {
		t.Fatalf("second generate: err = %v, want fs.ErrExist", err)
	}
	loaded, err := LoadMasterKey(path)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.key != first.key {
		t.Error("the existing key file was changed")
	}
}

func TestLoadMasterKeyRefusesOpenPermissions(t *testing.T) {
	for _, perm := range []fs.FileMode{0o644, 0o640, 0o604, 0o660, 0o666} {
		t.Run(fmt.Sprintf("%#o", perm), func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "master.key")
			if _, err := GenerateMasterKey(path); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(path, perm); err != nil {
				t.Fatal(err)
			}
			_, err := LoadMasterKey(path)
			if !errors.Is(err, ErrKeyFileMode) {
				t.Fatalf("err = %v, want ErrKeyFileMode", err)
			}
			if !strings.Contains(err.Error(), "chmod 600") {
				t.Errorf("error %q does not say how to fix it", err)
			}
		})
	}
}

func TestLoadMasterKeyAcceptsOwnerOnly(t *testing.T) {
	path := filepath.Join(t.TempDir(), "master.key")
	if _, err := GenerateMasterKey(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o400); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadMasterKey(path); err != nil {
		t.Fatalf("0400 key file: %v", err)
	}
}

func TestLoadMasterKeyRefusesWrongLength(t *testing.T) {
	for _, n := range []int{0, 1, KeySize - 1, KeySize + 1, 64} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "master.key")
			if err := os.WriteFile(path, make([]byte, n), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := LoadMasterKey(path); !errors.Is(err, ErrKeyFileFormat) {
				t.Fatalf("err = %v, want ErrKeyFileFormat", err)
			}
		})
	}
}

func TestLoadMasterKeyRefusesNonRegularFile(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "master.key")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadMasterKey(dir); !errors.Is(err, ErrKeyFileFormat) {
		t.Fatalf("err = %v, want ErrKeyFileFormat", err)
	}
}

func TestLoadMasterKeyMissingFile(t *testing.T) {
	_, err := LoadMasterKey(filepath.Join(t.TempDir(), "absent.key"))
	if !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("err = %v, want fs.ErrNotExist", err)
	}
}

func TestMasterKeyDoesNotPrintItsBytes(t *testing.T) {
	var m MasterKey
	for i := range m.key {
		m.key[i] = 0xAB
	}
	for _, format := range []string{"%v", "%+v", "%#v", "%s", "%x"} {
		for _, v := range []any{m, &m} {
			if out := fmt.Sprintf(format, v); strings.Contains(strings.ToLower(out), "abab") {
				t.Errorf("Sprintf(%q) shows key bytes: %s", format, out)
			}
		}
	}
}

// TestDeriveGivesAKeyPerPurpose checks that a derived key is the same for
// the same master key and purpose, so every broker of a cluster derives
// the same one, and differs for another purpose or another master key.
func TestDeriveGivesAKeyPerPurpose(t *testing.T) {
	dir := t.TempDir()
	a, err := GenerateMasterKey(filepath.Join(dir, "a.key"))
	if err != nil {
		t.Fatalf("generate: %v", err)
	}
	b, err := GenerateMasterKey(filepath.Join(dir, "b.key"))
	if err != nil {
		t.Fatalf("generate: %v", err)
	}
	again, err := LoadMasterKey(filepath.Join(dir, "a.key"))
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	k := a.Derive("sign-in")
	if len(k) != KeySize {
		t.Fatalf("derived key is %d bytes, want %d", len(k), KeySize)
	}
	if string(again.Derive("sign-in")) != string(k) {
		t.Error("the same master key and purpose derived different keys")
	}
	if string(a.Derive("other")) == string(k) {
		t.Error("two purposes derived the same key")
	}
	if string(b.Derive("sign-in")) == string(k) {
		t.Error("two master keys derived the same key")
	}
	if string(k) == string(a.key[:]) {
		t.Error("the derived key is the master key itself")
	}
}
