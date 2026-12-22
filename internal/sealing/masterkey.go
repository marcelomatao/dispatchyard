// Package sealing encrypts sensitive fields with a data key per customer. Each
// data key is stored only wrapped (encrypted) by a master key, which lives in a
// local key file for now and in the vault plugin later. Destroying a
// customer's data key makes every field sealed under it unreadable, while the
// ciphertext, and so the event log's hash chain over it, stays as it was.
package sealing

import (
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// KeySize is the size in bytes of master keys and data keys (AES-256).
const KeySize = 32

// Errors for the master key file. A missing file is reported with fs.ErrNotExist
// and an existing one that GenerateMasterKey will not overwrite with fs.ErrExist.
var (
	// ErrKeyFileMode is returned for a key file that its group or others may
	// read, write or execute.
	ErrKeyFileMode = errors.New("sealing: master key file is open to group or others")
	// ErrKeyFileFormat is returned for a key file that is not a regular file of
	// exactly KeySize bytes.
	ErrKeyFileFormat = errors.New("sealing: master key file is not a raw 32-byte key")
)

// MasterKey wraps and unwraps the customers' data keys. It never prints its
// bytes, so logging one by mistake does not leak it.
type MasterKey struct {
	key [KeySize]byte
}

// GenerateMasterKey writes a new random master key to path, readable and
// writable by its owner only (mode 0600), and returns it. The file holds the
// KeySize raw key bytes and nothing else. It refuses to replace an existing
// file: the error then matches fs.ErrExist, since overwriting a master key
// would make every customer's data unreadable.
func GenerateMasterKey(path string) (*MasterKey, error) {
	var m MasterKey
	if _, err := rand.Read(m.key[:]); err != nil {
		return nil, fmt.Errorf("sealing: generate master key: %w", err)
	}
	path = filepath.Clean(path)
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return nil, fmt.Errorf("sealing: create master key file: %w", err)
	}
	_, err = f.Write(m.key[:])
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		// The half-written file is ours (O_EXCL made it); remove it so a retry works.
		return nil, errors.Join(fmt.Errorf("sealing: write master key file: %w", err), os.Remove(path))
	}
	return &m, nil
}

// LoadMasterKey reads the master key file at path, as written by
// GenerateMasterKey: a regular file of exactly KeySize raw bytes. It refuses
// a file that group or others have any permission on (ErrKeyFileMode) and a
// file of any other size or kind (ErrKeyFileFormat).
func LoadMasterKey(path string) (*MasterKey, error) {
	f, err := os.Open(filepath.Clean(path)) //nolint:gosec // the operator names the key file
	if err != nil {
		return nil, fmt.Errorf("sealing: open master key file: %w", err)
	}
	defer f.Close() //nolint:errcheck // read only; a close error cannot lose data

	info, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("sealing: stat master key file: %w", err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%w: %s is a %s", ErrKeyFileFormat, path, info.Mode().Type())
	}
	if perm := info.Mode().Perm(); perm&0o077 != 0 {
		return nil, fmt.Errorf("%w: %s has mode %#o; run chmod 600 on it", ErrKeyFileMode, path, perm)
	}
	// Read one byte past the key, so a longer file is caught, not truncated.
	buf := make([]byte, KeySize+1)
	n, err := io.ReadFull(io.LimitReader(f, KeySize+1), buf)
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) && !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("sealing: read master key file: %w", err)
	}
	if n > KeySize {
		return nil, fmt.Errorf("%w: %s holds more than %d bytes", ErrKeyFileFormat, path, KeySize)
	}
	if n < KeySize {
		return nil, fmt.Errorf("%w: %s holds %d bytes, want %d", ErrKeyFileFormat, path, n, KeySize)
	}
	var m MasterKey
	copy(m.key[:], buf)
	clear(buf)
	return &m, nil
}

// Derive returns a KeySize key for purpose, derived from the master key
// with HKDF-SHA256, so a key for another use than wrapping data keys needs
// no file of its own and every broker that holds the master key derives
// the same one. Keys for different purposes are unrelated, and none
// reveals the master key.
func (m *MasterKey) Derive(purpose string) []byte {
	k, err := hkdf.Key(sha256.New, m.key[:], nil, "dispatchyard "+purpose, KeySize)
	if err != nil {
		// HKDF-SHA256 fails only for a length above 255*32 bytes.
		panic("sealing: derive: " + err.Error())
	}
	return k
}

// String hides the key bytes.
func (MasterKey) String() string { return "sealing.MasterKey(redacted)" }

// GoString hides the key bytes from %#v.
func (MasterKey) GoString() string { return "sealing.MasterKey(redacted)" }
