package join

import (
	"crypto/ecdsa"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/spiffe/go-spiffe/v2/svid/x509svid"
)

// The files of a machine's identity in its folder: its certificate and
// key together, so one rename replaces both, and the CA's certificate.
const (
	IdentityFile = "machine.pem"
	CAFile       = "machine-ca.crt"
)

// SaveIdentity writes id to dir, made for its owner only when missing:
// the certificate and key in one file readable by its owner only, each
// file replaced whole, so a crash leaves the old identity or the new one,
// never half of each.
func SaveIdentity(dir string, id *Identity) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("join: make %s: %w", dir, err)
	}
	// A folder made before, as a node's hostPath is, is its owner's too.
	if err := os.Chmod(dir, 0o700); err != nil { //nolint:gosec // a folder: its owner must enter it
		return fmt.Errorf("join: %s: %w", dir, err)
	}
	key, err := x509.MarshalPKCS8PrivateKey(id.Key)
	if err != nil {
		return err
	}
	pair := append(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: id.Cert.Raw}),
		pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: key})...)
	if err := replace(filepath.Join(dir, CAFile), pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: id.CA.Raw}), 0o644); err != nil {
		return err
	}
	return replace(filepath.Join(dir, IdentityFile), pair, 0o600)
}

// replace writes data to path through a temporary file renamed over it.
func replace(path string, data []byte, perm os.FileMode) error {
	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, perm) //nolint:gosec // the node's own folder
	if err != nil {
		return fmt.Errorf("join: write %s: %w", path, err)
	}
	err = f.Chmod(perm)
	if err == nil {
		_, err = f.Write(data)
	}
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp, path)
	}
	if err != nil {
		return errors.Join(fmt.Errorf("join: write %s: %w", path, err), os.Remove(tmp))
	}
	return nil
}

// LoadIdentity reads the identity SaveIdentity wrote to dir. It refuses a
// key that others can read, or that is not its certificate's.
func LoadIdentity(dir string) (*Identity, error) {
	path := filepath.Join(dir, IdentityFile)
	info, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("join: %w", err)
	}
	if info.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("join: %s can be read by others than its owner; run chmod 600 on it", path)
	}
	b, err := os.ReadFile(path) //nolint:gosec // the node's own folder
	if err != nil {
		return nil, fmt.Errorf("join: %w", err)
	}
	cb, rest := pem.Decode(b)
	kb, _ := pem.Decode(rest)
	if cb == nil || cb.Type != "CERTIFICATE" || kb == nil || kb.Type != "PRIVATE KEY" {
		return nil, fmt.Errorf("join: %s is not a certificate and its key in PEM", path)
	}
	svid, err := x509svid.ParseRaw(cb.Bytes, kb.Bytes)
	if err != nil {
		return nil, fmt.Errorf("join: the machine's certificate and key in %s: %w", path, err)
	}
	key, ok := svid.PrivateKey.(*ecdsa.PrivateKey)
	if !ok {
		return nil, errors.New("join: the machine's key is not an ECDSA key")
	}
	b, err = os.ReadFile(filepath.Join(dir, CAFile)) //nolint:gosec // the node's own folder
	if err != nil {
		return nil, fmt.Errorf("join: %w", err)
	}
	ca, err := parsePEMCert(string(b))
	if err != nil {
		return nil, err
	}
	return &Identity{Key: key, Cert: svid.Certificates[0], CA: ca, SPIFFEID: svid.ID.String()}, nil
}
