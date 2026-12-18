package answer

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestGenerateAndLoadKeyFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "answer.key")
	s, err := GenerateKeyFile(path)
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 || info.Size() != ed25519.SeedSize {
		t.Errorf("key file mode %v size %d, want 0600 and %d bytes", info.Mode().Perm(), info.Size(), ed25519.SeedSize)
	}
	loaded, err := LoadKeyFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !s.PublicKey().Key.Equal(loaded.PublicKey().Key) || s.KeyID() != loaded.KeyID() {
		t.Error("the loaded key is not the generated one")
	}
	if _, err := GenerateKeyFile(path); !errors.Is(err, fs.ErrExist) {
		t.Errorf("GenerateKeyFile over an existing file: %v, want fs.ErrExist", err)
	}
}

func TestLoadKeyFileRefuses(t *testing.T) {
	dir := t.TempDir()
	write := func(name string, data []byte, perm os.FileMode) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, data, perm); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(p, perm); err != nil {
			t.Fatal(err)
		}
		return p
	}
	seed := make([]byte, ed25519.SeedSize)
	tests := []struct {
		name string
		path string
		want error
	}{
		{"missing", filepath.Join(dir, "none"), fs.ErrNotExist},
		{"readable by group", write("group", seed, 0o640), ErrKeyFileMode},
		{"readable by others", write("others", seed, 0o604), ErrKeyFileMode},
		{"too short", write("short", seed[:31], 0o600), ErrKeyFileFormat},
		{"too long", write("long", append(seed, 0), 0o600), ErrKeyFileFormat},
		{"a directory", dir, ErrKeyFileFormat},
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := LoadKeyFile(tc.path); !errors.Is(err, tc.want) {
				t.Errorf("LoadKeyFile: %v, want %v", err, tc.want)
			}
		})
	}
}

// The key id is derived from the public key, so it can never name another key.
func TestKeyIDIsTheHashOfThePublicKey(t *testing.T) {
	s := testSigner(t)
	pub := s.PublicKey()
	sum := sha256.Sum256(pub.Key)
	if want := "ak_" + hex.EncodeToString(sum[:12]); pub.ID != want || s.KeyID() != want || KeyIDOf(pub.Key) != want {
		t.Errorf("key id %q, want %q", pub.ID, want)
	}
}

func TestNewKeysRefuses(t *testing.T) {
	a, b := testSigner(t).PublicKey(), otherSigner(t).PublicKey()
	tests := map[string]PublicKey{
		"id of another key": {ID: b.ID, Key: a.Key},
		"short key":         {ID: a.ID, Key: a.Key[:31]},
		"no id":             {Key: a.Key},
	}
	for name, k := range tests {
		t.Run(name, func(t *testing.T) {
			if _, err := NewKeys(k); !errors.Is(err, ErrInvalid) {
				t.Errorf("NewKeys: %v, want ErrInvalid", err)
			}
		})
	}
	keys, err := NewKeys(a, b)
	if err != nil {
		t.Fatal(err)
	}
	a.Key[0] ^= 1 // the set keeps its own copy
	if got, ok := keys.lookup(b.ID); !ok || !got.Equal(b.Key) {
		t.Error("lookup lost a key")
	}
	if got, ok := keys.lookup(a.ID); !ok || got.Equal(a.Key) {
		t.Error("the set shares the caller's key bytes")
	}
	if _, ok := keys.lookup("ak_unknown"); ok {
		t.Error("lookup found an unknown key")
	}
}

func TestSignerHidesItsKey(t *testing.T) {
	s := testSigner(t)
	seedHex := hex.EncodeToString(s.key.Seed())
	for _, out := range []string{fmt.Sprint(s), fmt.Sprintf("%v %+v %#v %s", s, s, s, s)} {
		if strings.Contains(out, seedHex) || !strings.Contains(out, "redacted") {
			t.Errorf("printed signer %q shows the key or no redaction", out)
		}
	}
}

// testSigner and otherSigner use fixed test-only seeds, so signatures are
// the same on every run.
func testSigner(t *testing.T) *Signer { return seedSigner(t, "test key 1") }

func otherSigner(t *testing.T) *Signer { return seedSigner(t, "test key 2") }

func seedSigner(t *testing.T, name string) *Signer {
	t.Helper()
	seed := sha256Seed(name)
	s, err := NewSigner(seed[:])
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// sha256Seed is the test-only seed named name.
func sha256Seed(name string) [32]byte {
	return sha256.Sum256([]byte("dispatchyard answer TEST ONLY " + name))
}
