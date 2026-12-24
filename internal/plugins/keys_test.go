package plugins

import (
	"crypto/ed25519"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A key that GenerateKey writes signs what its public key verifies, and is
// readable by its owner only.
func TestAGeneratedKeySignsWhatItsPublicKeyVerifies(t *testing.T) {
	path := filepath.Join(t.TempDir(), "acme.key")
	pub, err := GenerateKey(path)
	if err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("the key file: %v, %v; want mode 0600", info, err)
	}
	priv, err := LoadKey(path)
	if err != nil {
		t.Fatal(err)
	}
	manifest := []byte(`{"name":"fake","kind":"notifier","version":"1","needs":[]}`)
	sig := Sign(priv, []byte("program"), manifest)
	back, err := ParsePublicKey(PublicKeyText(pub))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Verify([]ed25519.PublicKey{back}, []byte("program"), manifest, sig); err != nil {
		t.Fatalf("verify: %v", err)
	}
	if fp := Fingerprint(pub); !strings.HasPrefix(fp, "sha256:") || len(fp) != len("sha256:")+64 {
		t.Errorf("fingerprint %q", fp)
	}
}

// GenerateKey never replaces a key, which would lose the one every broker
// trusts.
func TestGenerateKeyRefusesToReplaceAFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "acme.key")
	if err := os.WriteFile(path, []byte("kept"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := GenerateKey(path); err == nil {
		t.Fatal("GenerateKey replaced a file")
	}
	if b, _ := os.ReadFile(path); string(b) != "kept" {
		t.Errorf("the file now holds %q", b)
	}
}

// LoadKey refuses a key others can read, and a file that is no key.
func TestLoadKeyRefuses(t *testing.T) {
	dir := t.TempDir()
	open := filepath.Join(dir, "open.key")
	if _, err := GenerateKey(open); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(open, 0o640); err != nil {
		t.Fatal(err)
	}
	notKey := filepath.Join(dir, "not.key")
	if err := os.WriteFile(notKey, []byte("-----BEGIN PUBLIC KEY-----\nAAAA\n-----END PUBLIC KEY-----\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{open, notKey} {
		if _, err := LoadKey(path); !errors.Is(err, ErrInvalid) {
			t.Errorf("LoadKey(%s) = %v, want ErrInvalid", filepath.Base(path), err)
		}
	}
	if _, err := LoadKey(filepath.Join(dir, "missing.key")); err == nil {
		t.Error("LoadKey read a missing file")
	}
}
