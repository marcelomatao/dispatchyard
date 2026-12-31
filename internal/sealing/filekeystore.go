package sealing

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
)

// maxWrappedKey bounds what Get reads from a key file: a wrapped key is a
// version byte, a nonce, the customer's kept keys and a tag. Each removed
// record adds about 1.5 KB, so this has room for some 2,500 of them.
const maxWrappedKey = 4 << 20

const (
	// tempPrefix starts the name of a key file that is being written, before
	// the customer's name in the store and a random part.
	tempPrefix = ".put-"
	// tempFor is how old such a file is when the store takes it for one that
	// a process left when it was stopped.
	tempFor = time.Hour
)

// FileKeyStore is a KeyStore in a directory of its own, for local mode. Each
// customer's wrapped key is a file named after the SHA-256 of the customer id,
// so no id can name a path outside the directory; a destroyed customer has an
// empty tombstone file in its place. The directory is its owner's only (mode
// 0700) and so is every file (0600). It is safe for concurrent use within one
// process; local mode runs one broker on its directory.
//
// A process that is stopped while it writes a key leaves a temporary file.
// Replace and Destroy delete those of their customer first, so none keeps a
// key that they remove, and OpenFileKeyStore deletes every old one.
type FileKeyStore struct {
	dir string
	mu  sync.Mutex // held while a key is put or destroyed
}

var _ KeyStore = (*FileKeyStore)(nil)

// OpenFileKeyStore returns the store in dir, making dir with mode 0700 when it
// is missing. It refuses a directory its group or others have any permission
// on, with an error matching ErrKeyFileMode.
func OpenFileKeyStore(dir string) (*FileKeyStore, error) {
	dir = filepath.Clean(dir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("sealing: key store: %w", err)
	}
	info, err := os.Stat(dir)
	if err != nil {
		return nil, fmt.Errorf("sealing: key store: %w", err)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("sealing: key store: %s is not a directory", dir)
	}
	if perm := info.Mode().Perm(); perm&0o077 != 0 {
		return nil, fmt.Errorf("%w: %s has mode %#o; run chmod 700 on it", ErrKeyFileMode, dir, perm)
	}
	s := &FileKeyStore{dir: dir}
	return s, s.removeTemps("", tempFor)
}

// removeTemps deletes the temporary files of the customer whose name in the
// store is name, or everyone's for "", that are at least age old.
func (s *FileKeyStore) removeTemps(name string, age time.Duration) error {
	files, err := os.ReadDir(s.dir)
	if err != nil {
		return fmt.Errorf("sealing: key store: %w", err)
	}
	for _, f := range files {
		if !strings.HasPrefix(f.Name(), tempPrefix+name) {
			continue
		}
		info, err := f.Info()
		if err == nil && time.Since(info.ModTime()) >= age {
			err = os.Remove(filepath.Join(s.dir, f.Name()))
		}
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("sealing: key store: delete a leftover: %w", err)
		}
	}
	return nil
}

// Get returns the customer's wrapped key.
func (s *FileKeyStore) Get(_ context.Context, customer eventlog.CustomerID) ([]byte, error) {
	keyPath, tombstone := s.paths(customer)
	if _, err := os.Lstat(tombstone); err == nil {
		return nil, fmt.Errorf("%w: %q", ErrKeyDestroyed, customer)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("sealing: key store: %w", err)
	}
	f, err := os.Open(keyPath) //nolint:gosec // the name is a hash made here, inside the store's directory
	if errors.Is(err, fs.ErrNotExist) {
		if _, err := os.Lstat(tombstone); err == nil { // destroyed since the first look
			return nil, fmt.Errorf("%w: %q", ErrKeyDestroyed, customer)
		}
		return nil, fmt.Errorf("%w: %q", ErrNoKey, customer)
	}
	if err != nil {
		return nil, fmt.Errorf("sealing: key store: %w", err)
	}
	defer f.Close() //nolint:errcheck // read only; a close error cannot lose data
	wrapped, err := io.ReadAll(io.LimitReader(f, maxWrappedKey+1))
	if err != nil {
		return nil, fmt.Errorf("sealing: key store: read the key of %q: %w", customer, err)
	}
	if len(wrapped) > maxWrappedKey {
		return nil, fmt.Errorf("sealing: key store: the key file of %q is over %d bytes", customer, maxWrappedKey)
	}
	return wrapped, nil
}

// Put writes wrapped to a temporary file, syncs it and links it in under the
// customer's name, which fails when a key is there already: so a key is never
// half written or replaced.
func (s *FileKeyStore) Put(ctx context.Context, customer eventlog.CustomerID, wrapped []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	keyPath, tombstone := s.paths(customer)
	if _, err := os.Lstat(tombstone); err == nil {
		return fmt.Errorf("%w: %q", ErrKeyDestroyed, customer)
	}
	tmp, err := s.write(customer, wrapped)
	if err != nil {
		return err
	}
	defer os.Remove(tmp) //nolint:errcheck // gone already once linked; a leftover holds only a wrapped key
	if err := os.Link(tmp, keyPath); errors.Is(err, fs.ErrExist) {
		return fmt.Errorf("%w: %q", ErrKeyExists, customer)
	} else if err != nil {
		return s.lost(ctx, customer, err, ErrKeyExists)
	}
	return s.placed(customer)
}

// lost says why another process deleted a temporary file before it was put
// in place: the customer's key was destroyed, or is there and gives has.
// Any other err is returned as it is.
func (s *FileKeyStore) lost(ctx context.Context, customer eventlog.CustomerID, err, has error) error {
	if errors.Is(err, fs.ErrNotExist) {
		switch _, now := s.Get(ctx, customer); {
		case now == nil:
			return fmt.Errorf("%w: %q", has, customer)
		case errors.Is(now, ErrKeyDestroyed):
			return now
		}
	}
	return fmt.Errorf("sealing: key store: %w", err)
}

// placed makes a key file just put in place durable. When another process
// destroyed the customer's key meanwhile, it deletes the file again.
func (s *FileKeyStore) placed(customer eventlog.CustomerID) error {
	keyPath, tombstone := s.paths(customer)
	_, err := os.Lstat(tombstone)
	if errors.Is(err, fs.ErrNotExist) {
		return s.syncDir()
	}
	if err != nil {
		return fmt.Errorf("sealing: key store: %w", err)
	}
	if err := os.Remove(keyPath); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("sealing: key store: %w", err)
	}
	return errors.Join(fmt.Errorf("%w: %q", ErrKeyDestroyed, customer), s.syncDir())
}

// write writes wrapped to a new temporary file, synced, and returns its path.
func (s *FileKeyStore) write(customer eventlog.CustomerID, wrapped []byte) (string, error) {
	if len(wrapped) > maxWrappedKey {
		return "", fmt.Errorf("sealing: key store: the key of %q is over %d bytes", customer, maxWrappedKey)
	}
	tmp, err := os.CreateTemp(s.dir, tempPrefix+nameOf(customer)+"-*") // mode 0600
	if err != nil {
		return "", fmt.Errorf("sealing: key store: %w", err)
	}
	_, err = tmp.Write(wrapped)
	if err == nil {
		err = tmp.Sync()
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return "", errors.Join(fmt.Errorf("sealing: key store: write the key of %q: %w", customer, err), os.Remove(tmp.Name()))
	}
	return tmp.Name(), nil
}

// Replace deletes the temporary files left of the customer's keys, writes
// next to one, syncs it and renames it over the customer's key file, so a
// reader finds the one or the other. The disk may keep the old file's blocks
// until it uses them again.
func (s *FileKeyStore) Replace(ctx context.Context, customer eventlog.CustomerID, was, next []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	now, err := s.Get(ctx, customer)
	if err != nil {
		return err
	}
	if !bytes.Equal(now, was) {
		return fmt.Errorf("%w: %q", ErrKeyChanged, customer)
	}
	if err := s.removeTemps(nameOf(customer), 0); err != nil {
		return err
	}
	tmp, err := s.write(customer, next)
	if err != nil {
		return err
	}
	keyPath, _ := s.paths(customer)
	if err := os.Rename(tmp, keyPath); err != nil {
		_ = os.Remove(tmp) // the next Replace deletes it otherwise
		return s.lost(ctx, customer, err, ErrKeyChanged)
	}
	return s.placed(customer)
}

// Destroy writes the customer's tombstone first, then deletes the key file
// and what is left of others, so a crash between the two still leaves the
// customer destroyed.
func (s *FileKeyStore) Destroy(_ context.Context, customer eventlog.CustomerID) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	keyPath, tombstone := s.paths(customer)
	f, err := os.OpenFile(tombstone, os.O_WRONLY|os.O_CREATE, 0o600) //nolint:gosec // a hash made here
	if err != nil {
		return fmt.Errorf("sealing: key store: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("sealing: key store: %w", err)
	}
	if err := s.syncDir(); err != nil {
		return err
	}
	if err := os.Remove(keyPath); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("sealing: key store: %w", err)
	}
	if err := s.removeTemps(nameOf(customer), 0); err != nil {
		return err
	}
	return s.syncDir()
}

// nameOf is the customer's name in the store.
func nameOf(customer eventlog.CustomerID) string {
	sum := sha256.Sum256([]byte(customer))
	return hex.EncodeToString(sum[:])
}

// paths returns the customer's key file and tombstone.
func (s *FileKeyStore) paths(customer eventlog.CustomerID) (keyPath, tombstone string) {
	name := filepath.Join(s.dir, nameOf(customer))
	return name + ".key", name + ".destroyed"
}

// syncDir makes the directory's entries durable.
func (s *FileKeyStore) syncDir() error {
	d, err := os.Open(s.dir)
	if err != nil {
		return fmt.Errorf("sealing: key store: %w", err)
	}
	err = d.Sync()
	if cerr := d.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return fmt.Errorf("sealing: key store: sync %s: %w", s.dir, err)
	}
	return nil
}
