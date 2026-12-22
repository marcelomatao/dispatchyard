package config

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/spiffe/go-spiffe/v2/spiffeid"

	"github.com/marcelomatao/dispatchyard/internal/identity/machine"
)

// The machine CA loads from the files keys machine-ca writes; a key that
// others can read, or that is not the certificate's, is refused.
func TestLoadMachineCA(t *testing.T) {
	if _, ok, err := LoadMachineCA("", ""); ok || err != nil {
		t.Errorf("no files: %v, %v", ok, err)
	}
	td := spiffeid.RequireTrustDomainFromString("dy.example.test")
	dir := t.TempDir()
	cert, key := filepath.Join(dir, "machine-ca.crt"), filepath.Join(dir, "machine-ca.key")
	if err := machine.GenerateCAFiles(cert, key, td, time.Now(), time.Hour); err != nil {
		t.Fatal(err)
	}
	ca, ok, err := LoadMachineCA(cert, key)
	if err != nil || !ok || ca.TrustDomain() != td {
		t.Fatalf("LoadMachineCA = %v, %v, %v", ca, ok, err)
	}

	other := filepath.Join(t.TempDir(), "other")
	if err := machine.GenerateCAFiles(other+".crt", other+".key", td, time.Now(), time.Hour); err != nil {
		t.Fatal(err)
	}
	if _, _, err := LoadMachineCA(cert, other+".key"); !errors.Is(err, ErrInvalid) {
		t.Errorf("another CA's key: %v, want ErrInvalid", err)
	}
	if err := os.Chmod(key, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := LoadMachineCA(cert, key); !errors.Is(err, ErrUnsafe) || strings.Contains(err.Error(), "PRIVATE KEY") {
		t.Errorf("a key others can read: %v, want ErrUnsafe", err)
	}
}
