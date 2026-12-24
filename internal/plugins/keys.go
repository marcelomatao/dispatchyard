package plugins

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/pem"
	"fmt"
	"io"
	"os"
)

// maxKeyFile bounds a publisher's private key file.
const maxKeyFile = 4 << 10

// GenerateKey makes a publisher's key pair. It writes the private key to
// path, as PKCS #8 in PEM, readable by its owner only, and refuses to
// replace a file that is there. It returns the public key.
func GenerateKey(path string) (ed25519.PublicKey, error) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("plugins: make a key: %w", err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		return nil, fmt.Errorf("plugins: make a key: %w", err)
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) //nolint:gosec // the publisher names the file
	if err != nil {
		return nil, fmt.Errorf("plugins: the key file: %w", err)
	}
	if err := pem.Encode(f, &pem.Block{Type: "PRIVATE KEY", Bytes: der}); err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("plugins: write the key file: %w", err)
	}
	if err := f.Close(); err != nil {
		return nil, fmt.Errorf("plugins: write the key file: %w", err)
	}
	return pub, nil
}

// LoadKey reads a publisher's private key that GenerateKey wrote. It
// refuses a file that anyone but its owner can read, so that a key left
// open is noticed before it signs.
func LoadKey(path string) (ed25519.PrivateKey, error) {
	f, err := os.Open(path) //nolint:gosec // the publisher names the file
	if err != nil {
		return nil, fmt.Errorf("plugins: the key file: %w", err)
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("plugins: the key file: %w", err)
	}
	if info.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("%w: the key file %s can be read by others than its owner (mode %v); "+
			"chmod 600 it", ErrInvalid, path, info.Mode().Perm())
	}
	b, err := io.ReadAll(io.LimitReader(f, maxKeyFile+1))
	if err != nil {
		return nil, fmt.Errorf("plugins: the key file: %w", err)
	}
	block, _ := pem.Decode(b)
	if len(b) > maxKeyFile || block == nil || block.Type != "PRIVATE KEY" {
		return nil, fmt.Errorf("%w: the key file %s holds no PEM private key", ErrInvalid, path)
	}
	k, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	priv, ok := k.(ed25519.PrivateKey)
	if err != nil || !ok {
		return nil, fmt.Errorf("%w: the key file %s holds no Ed25519 private key", ErrInvalid, path)
	}
	return priv, nil
}

// PublicKeyText is a public key as a plugins file names a publisher's:
// base64.
func PublicKeyText(k ed25519.PublicKey) string {
	return base64.StdEncoding.EncodeToString(k)
}

// ParsePublicKey reads a public key as PublicKeyText writes it.
func ParsePublicKey(s string) (ed25519.PublicKey, error) {
	return publicKey(s)
}

// Fingerprint is the SHA-256 of a public key, to compare by eye or over
// the phone before trusting it.
func Fingerprint(k ed25519.PublicKey) string {
	sum := sha256.Sum256(k)
	return "sha256:" + hex.EncodeToString(sum[:])
}
