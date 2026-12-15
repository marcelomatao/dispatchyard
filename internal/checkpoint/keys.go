package checkpoint

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
)

// Errors for key files. A missing file is reported with fs.ErrNotExist and an
// existing one that GenerateKey will not overwrite with fs.ErrExist.
var (
	// ErrKeyFileMode is returned for a private key file that group or others
	// have any permission on, or a public key file they may write.
	ErrKeyFileMode = errors.New("checkpoint: key file permissions are too open")
	// ErrKeyFileFormat is returned for a key file that is not a regular file
	// holding one PEM-encoded Ed25519 key.
	ErrKeyFileFormat = errors.New("checkpoint: key file is not a PEM Ed25519 key")
)

// maxKeyFileSize bounds what is read from a key file; a PEM Ed25519 key is
// far smaller.
const maxKeyFileSize = 4 << 10

// PEM block types: PKCS #8 for the private key and PKIX for the public key,
// the forms other tools (openssl among them) read too.
const (
	privatePEMType = "PRIVATE KEY"
	publicPEMType  = "PUBLIC KEY"
)

// GenerateKey makes a new Ed25519 key pair named id in dir: id.key holds the
// private key (mode 0600) and id.pub the public key (mode 0644), each PEM
// encoded. It refuses to replace either file: the error then matches
// fs.ErrExist, and no file of the pair is left half made.
func GenerateKey(dir, id string) (*Signer, error) {
	if err := validKeyID(id); err != nil {
		return nil, err
	}
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("checkpoint: generate key: %w", err)
	}
	privDER, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		return nil, fmt.Errorf("checkpoint: encode private key: %w", err)
	}
	pubDER, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		return nil, fmt.Errorf("checkpoint: encode public key: %w", err)
	}
	privPath, pubPath := keyPaths(dir, id)
	if err := writeNewFile(privPath, pem.EncodeToMemory(&pem.Block{Type: privatePEMType, Bytes: privDER}), 0o600); err != nil {
		return nil, err
	}
	if err := writeNewFile(pubPath, pem.EncodeToMemory(&pem.Block{Type: publicPEMType, Bytes: pubDER}), 0o644); err != nil {
		return nil, errors.Join(err, os.Remove(privPath))
	}
	return NewSigner(id, priv)
}

// LoadSigner reads the private key id.key from dir, as GenerateKey wrote it.
// It refuses a file that group or others have any permission on.
func LoadSigner(dir, id string) (*Signer, error) {
	if err := validKeyID(id); err != nil {
		return nil, err
	}
	path, _ := keyPaths(dir, id)
	der, err := readPEMFile(path, privatePEMType, 0o077)
	if err != nil {
		return nil, err
	}
	key, err := x509.ParsePKCS8PrivateKey(der)
	if err != nil {
		return nil, fmt.Errorf("%w: %s: %w", ErrKeyFileFormat, path, err)
	}
	priv, ok := key.(ed25519.PrivateKey)
	if !ok {
		return nil, fmt.Errorf("%w: %s holds a %T", ErrKeyFileFormat, path, key)
	}
	return NewSigner(id, priv)
}

// LoadPublicKey reads the public key id.pub from dir. It refuses a file that
// group or others may write, since whoever can replace it can forge checkpoints.
func LoadPublicKey(dir, id string) (ed25519.PublicKey, error) {
	if err := validKeyID(id); err != nil {
		return nil, err
	}
	_, path := keyPaths(dir, id)
	der, err := readPEMFile(path, publicPEMType, 0o022)
	if err != nil {
		return nil, err
	}
	key, err := x509.ParsePKIXPublicKey(der)
	if err != nil {
		return nil, fmt.Errorf("%w: %s: %w", ErrKeyFileFormat, path, err)
	}
	pub, ok := key.(ed25519.PublicKey)
	if !ok {
		return nil, fmt.Errorf("%w: %s holds a %T", ErrKeyFileFormat, path, key)
	}
	return pub, nil
}

// LoadVerifier returns a verifier that trusts the public keys ids in dir.
func LoadVerifier(dir string, ids ...string) (*Verifier, error) {
	keys := make(map[string]ed25519.PublicKey, len(ids))
	for _, id := range ids {
		pub, err := LoadPublicKey(dir, id)
		if err != nil {
			return nil, err
		}
		keys[id] = pub
	}
	return NewVerifier(keys)
}

// keyPaths returns the private and public key file paths; id must be valid.
func keyPaths(dir, id string) (private, public string) {
	base := filepath.Join(filepath.Clean(dir), id)
	return base + ".key", base + ".pub"
}

// writeNewFile creates path with exactly perm (whatever the umask) and data,
// refusing an existing file. A file it made but could not finish is removed.
func writeNewFile(path string, data []byte, perm fs.FileMode) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm) //nolint:gosec // path is the operator's dir and a checked key id
	if err != nil {
		return fmt.Errorf("checkpoint: create key file: %w", err)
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
	if err != nil {
		return errors.Join(fmt.Errorf("checkpoint: write key file: %w", err), os.Remove(path))
	}
	return nil
}

// readPEMFile reads the one PEM block of type want from path, refusing a
// file whose permission bits meet denied.
func readPEMFile(path, want string, denied fs.FileMode) ([]byte, error) {
	f, err := os.Open(path) //nolint:gosec // path is the operator's dir and a checked key id
	if err != nil {
		return nil, fmt.Errorf("checkpoint: open key file: %w", err)
	}
	defer f.Close() //nolint:errcheck // read only; a close error cannot lose data

	info, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("checkpoint: stat key file: %w", err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%w: %s is a %s", ErrKeyFileFormat, path, info.Mode().Type())
	}
	if perm := info.Mode().Perm(); perm&denied != 0 {
		return nil, fmt.Errorf("%w: %s has mode %#o", ErrKeyFileMode, path, perm)
	}
	data, err := io.ReadAll(io.LimitReader(f, maxKeyFileSize+1))
	if err != nil {
		return nil, fmt.Errorf("checkpoint: read key file: %w", err)
	}
	if len(data) > maxKeyFileSize {
		return nil, fmt.Errorf("%w: %s is over %d bytes", ErrKeyFileFormat, path, maxKeyFileSize)
	}
	block, rest := pem.Decode(data)
	if block == nil || block.Type != want || len(bytes.TrimSpace(rest)) != 0 {
		return nil, fmt.Errorf("%w: %s is not one PEM %q block", ErrKeyFileFormat, path, want)
	}
	return block.Bytes, nil
}
