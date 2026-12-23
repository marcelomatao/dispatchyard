package join

import (
	"encoding/pem"
	"os"
	"path/filepath"
	"testing"
)

// A saved identity loads as it was, its key for its owner only; a renewal
// replaces it whole; a key others can read, or another certificate's, is
// refused.
func TestSaveAndLoadIdentity(t *testing.T) {
	s, _ := newService(t)
	c := broker(t, s)
	code, _, err := s.MakeCode(t.Context(), "acme", "user:ana", "builder-1")
	if err != nil {
		t.Fatal(err)
	}
	id, err := c.Join(t.Context(), code)
	if err != nil {
		t.Fatal(err)
	}
	// A folder made before, open to others, as a node's hostPath is, is
	// made its owner's.
	dir := filepath.Join(t.TempDir(), "node")
	if err := os.Mkdir(dir, 0o755); err != nil { //nolint:gosec // the test's folder, made open on purpose
		t.Fatal(err)
	}
	if err := SaveIdentity(dir, id); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]os.FileMode{IdentityFile: 0o600, CAFile: 0o644, ".": 0o700} {
		info, err := os.Stat(filepath.Join(dir, name))
		if err != nil || info.Mode().Perm() != want {
			t.Errorf("%s: %v, %v; want mode %v", name, info, err, want)
		}
	}
	got, err := LoadIdentity(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Key.Equal(id.Key) || !got.Cert.Equal(id.Cert) || !got.CA.Equal(id.CA) || got.SPIFFEID != id.SPIFFEID {
		t.Errorf("loaded %s, saved %s", got.SPIFFEID, id.SPIFFEID)
	}

	next, err := c.Renew(t.Context(), got)
	if err != nil {
		t.Fatal(err)
	}
	if err := SaveIdentity(dir, next); err != nil {
		t.Fatal(err)
	}
	if got, err := LoadIdentity(dir); err != nil || !got.Cert.Equal(next.Cert) {
		t.Errorf("after the renewal: %v", err)
	}
	if left, _ := filepath.Glob(filepath.Join(dir, "*.tmp")); len(left) > 0 {
		t.Errorf("files left behind: %v", left)
	}

	// The old key under the new certificate.
	pair, err := os.ReadFile(filepath.Join(dir, IdentityFile))
	if err != nil {
		t.Fatal(err)
	}
	old := filepath.Join(t.TempDir(), "old")
	if err := SaveIdentity(old, id); err != nil {
		t.Fatal(err)
	}
	oldPair, err := os.ReadFile(filepath.Join(old, IdentityFile))
	if err != nil {
		t.Fatal(err)
	}
	newCert, _ := pem.Decode(pair)
	_, oldKey := pem.Decode(oldPair)
	mixed := append(pem.EncodeToMemory(newCert), oldKey...)
	if err := os.WriteFile(filepath.Join(old, IdentityFile), mixed, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadIdentity(old); err == nil {
		t.Error("a key that is not its certificate's loaded")
	}
	if err := os.Chmod(filepath.Join(dir, IdentityFile), 0o640); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadIdentity(dir); err == nil {
		t.Error("a key others can read loaded")
	}
}
