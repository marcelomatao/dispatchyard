package machine

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/spiffe/go-spiffe/v2/spiffeid"
)

// The CA's files load as the CA, its key for its owner only, and are never
// replaced.
func TestGenerateCAFiles(t *testing.T) {
	dir := t.TempDir()
	cert, key := filepath.Join(dir, "machine-ca.crt"), filepath.Join(dir, "machine-ca.key")
	if err := GenerateCAFiles(cert, key, td, t0, time.Hour); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]os.FileMode{cert: 0o644, key: 0o600} {
		info, err := os.Stat(path)
		if err != nil || info.Mode().Perm() != want {
			t.Errorf("%s: %v, %v; want mode %v", path, info, err, want)
		}
	}
	cb, err := os.ReadFile(cert)
	if err != nil {
		t.Fatal(err)
	}
	kb, err := os.ReadFile(key)
	if err != nil {
		t.Fatal(err)
	}
	if ca, err := LoadCA(cb, kb); err != nil || ca.TrustDomain() != td {
		t.Errorf("LoadCA = %v, %v", ca, err)
	}
	if err := GenerateCAFiles(cert, filepath.Join(dir, "other.key"), td, t0, time.Hour); !errors.Is(err, ErrInvalid) {
		t.Errorf("over an existing certificate: %v, want ErrInvalid", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "other.key")); err == nil {
		t.Error("a refused CA left a key behind")
	}
	if err := GenerateCAFiles(filepath.Join(dir, "a.crt"), filepath.Join(dir, "a.key"), spiffeid.TrustDomain{}, t0, time.Hour); !errors.Is(err, ErrInvalid) {
		t.Errorf("no trust domain: %v, want ErrInvalid", err)
	}
}
