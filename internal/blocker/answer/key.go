package answer

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// Errors for the signing key file. A missing file is reported with
// fs.ErrNotExist and an existing one GenerateKeyFile will not overwrite with
// fs.ErrExist.
var (
	// ErrKeyFileMode is returned for a key file its group or others have any
	// permission on.
	ErrKeyFileMode = errors.New("answer: signing key file is open to group or others")
	// ErrKeyFileFormat is returned for a key file that is not a regular file
	// of exactly ed25519.SeedSize bytes.
	ErrKeyFileFormat = errors.New("answer: signing key file is not a raw 32-byte Ed25519 seed")
)

// ErrInvalid is returned for a key, an answer or a request to sign one that
// breaks a rule of this package. Its message names the field, never its text.
var ErrInvalid = errors.New("answer: invalid")

// keyIDPrefix starts every key id.
const keyIDPrefix = "ak_"

// PublicKey is a broker's answer-signing public key and its id, as clients
// are given it to check answers.
type PublicKey struct {
	ID  string
	Key ed25519.PublicKey
}

// KeyIDOf returns the id of pub: "ak_" and the first 12 bytes of the SHA-256
// hash of its 32 raw bytes, in lower-case hex. Since the id comes from the
// key, a key set can never pair an id with the wrong key.
func KeyIDOf(pub ed25519.PublicKey) string {
	sum := sha256.Sum256(pub)
	return keyIDPrefix + hex.EncodeToString(sum[:12])
}

// Signer signs answers with the broker's Ed25519 key. It never prints the
// key, so logging one by mistake does not leak it.
type Signer struct {
	id  string
	key ed25519.PrivateKey
}

// NewSigner returns a signer for the Ed25519 private key made from seed.
func NewSigner(seed []byte) (*Signer, error) {
	if len(seed) != ed25519.SeedSize {
		return nil, fmt.Errorf("%w: seed is %d bytes, want %d", ErrInvalid, len(seed), ed25519.SeedSize)
	}
	key := ed25519.NewKeyFromSeed(seed)
	pub, _ := key.Public().(ed25519.PublicKey) //nolint:errcheck // an ed25519.PrivateKey's Public is always an ed25519.PublicKey
	return &Signer{id: KeyIDOf(pub), key: key}, nil
}

// GenerateKeyFile writes a new random signing key to path, as its raw 32-byte
// seed, readable and writable by its owner only (mode 0600), and returns its
// signer. It refuses to replace an existing file: the error then matches
// fs.ErrExist, since the old key may still be the one clients trust.
func GenerateKeyFile(path string) (*Signer, error) {
	seed := make([]byte, ed25519.SeedSize)
	defer clear(seed)
	if _, err := rand.Read(seed); err != nil {
		return nil, fmt.Errorf("answer: generate signing key: %w", err)
	}
	path = filepath.Clean(path)
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return nil, fmt.Errorf("answer: create signing key file: %w", err)
	}
	err = f.Chmod(0o600) // whatever the umask
	if err == nil {
		_, err = f.Write(seed)
	}
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		// The half-written file is ours (O_EXCL made it); remove it so a retry works.
		return nil, errors.Join(fmt.Errorf("answer: write signing key file: %w", err), os.Remove(path))
	}
	return NewSigner(seed)
}

// LoadKeyFile reads the signing key file GenerateKeyFile wrote. It refuses a
// file group or others have any permission on (ErrKeyFileMode) and a file of
// any other size or kind (ErrKeyFileFormat).
func LoadKeyFile(path string) (*Signer, error) {
	f, err := os.Open(filepath.Clean(path)) //nolint:gosec // the operator names the key file
	if err != nil {
		return nil, fmt.Errorf("answer: open signing key file: %w", err)
	}
	defer f.Close() //nolint:errcheck // read only; a close error cannot lose data

	info, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("answer: stat signing key file: %w", err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%w: %s is a %s", ErrKeyFileFormat, path, info.Mode().Type())
	}
	if perm := info.Mode().Perm(); perm&0o077 != 0 {
		return nil, fmt.Errorf("%w: %s has mode %#o; run chmod 600 on it", ErrKeyFileMode, path, perm)
	}
	// Read one byte past the seed, so a longer file is caught, not truncated.
	buf := make([]byte, ed25519.SeedSize+1)
	defer clear(buf)
	n, err := io.ReadFull(io.LimitReader(f, ed25519.SeedSize+1), buf)
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) && !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("answer: read signing key file: %w", err)
	}
	if n != ed25519.SeedSize {
		return nil, fmt.Errorf("%w: %s holds %d bytes or more, want %d", ErrKeyFileFormat, path, n, ed25519.SeedSize)
	}
	return NewSigner(buf[:n])
}

// KeyID returns the id of the signer's key, which every answer it signs names.
func (s *Signer) KeyID() string { return s.id }

// PublicKey returns the public half of the signer's key, to publish.
func (s *Signer) PublicKey() PublicKey {
	pub, _ := s.key.Public().(ed25519.PublicKey) //nolint:errcheck // an ed25519.PrivateKey's Public is always an ed25519.PublicKey
	return PublicKey{ID: s.id, Key: pub}
}

// String hides the key bytes.
func (s *Signer) String() string { return fmt.Sprintf("answer.Signer(%s, key redacted)", s.id) }

// GoString hides the key bytes from %#v.
func (s *Signer) GoString() string { return s.String() }

// Keys is the set of public keys a checker trusts, by key id.
type Keys struct {
	keys map[string]ed25519.PublicKey
}

// NewKeys returns a set trusting keys. It keeps its own copies, and refuses
// a key of the wrong size or under an id that is not KeyIDOf its key.
func NewKeys(keys ...PublicKey) (*Keys, error) {
	k := &Keys{keys: make(map[string]ed25519.PublicKey, len(keys))}
	for _, pub := range keys {
		if len(pub.Key) != ed25519.PublicKeySize {
			return nil, fmt.Errorf("%w: public key %q is %d bytes, want %d", ErrInvalid, pub.ID, len(pub.Key), ed25519.PublicKeySize)
		}
		if pub.ID != KeyIDOf(pub.Key) {
			return nil, fmt.Errorf("%w: key id %q is not the id of its key", ErrInvalid, pub.ID)
		}
		k.keys[pub.ID] = append(ed25519.PublicKey(nil), pub.Key...)
	}
	return k, nil
}

func (k *Keys) lookup(id string) (ed25519.PublicKey, bool) {
	pub, ok := k.keys[id]
	return pub, ok
}
