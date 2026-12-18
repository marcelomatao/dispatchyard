package checkpoint

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
)

// FolderStore keeps checkpoints as files: one folder per customer, named by
// the SHA-256 of the customer id so any id is a safe name, and one file per
// checkpoint, named by its seq padded to 20 digits so names list in seq order.
// Each file is written to a temp file and renamed into place, mode 0600. It
// assumes one writer per folder; the lock covers one process.
type FolderStore struct {
	dir string
	mu  sync.Mutex
}

var _ Store = (*FolderStore)(nil)

const (
	fileSuffix  = ".ckpt"
	seqDigits   = 20 // the digits of the largest uint64
	maxFileSize = 4 << 10
)

// NewFolderStore returns a store in dir, creating it (mode 0700) if needed.
func NewFolderStore(dir string) (*FolderStore, error) {
	dir = filepath.Clean(dir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("checkpoint: create store folder: %w", err)
	}
	return &FolderStore{dir: dir}, nil
}

// Append implements Store.
func (s *FolderStore) Append(_ context.Context, c Checkpoint) error {
	if err := c.validate(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	dir := s.customerDir(c.Customer)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("checkpoint: create customer folder: %w", err)
	}
	seqs, err := listSeqs(dir)
	if err != nil {
		return err
	}
	if n := len(seqs); n > 0 && seqs[n-1] >= c.Anchor.Seq {
		return fmt.Errorf("%w: seq %d, latest is %d", ErrStale, c.Anchor.Seq, seqs[n-1])
	}
	return writeAtomic(dir, fileName(c.Anchor.Seq), c.MarshalBinary())
}

// List implements Store. A file whose contents disagree with its name or its
// folder gives an error that wraps ErrMalformed.
func (s *FolderStore) List(_ context.Context, customer eventlog.CustomerID) ([]Checkpoint, error) {
	dir := s.customerDir(customer)
	seqs, err := listSeqs(dir)
	if err != nil || len(seqs) == 0 {
		return nil, err
	}
	out := make([]Checkpoint, 0, len(seqs))
	for _, seq := range seqs {
		c, err := readNamed(dir, customer, seq)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, nil
}

// Latest implements Store. It reads only the newest file, so it costs the
// same however many checkpoints the folder holds.
func (s *FolderStore) Latest(_ context.Context, customer eventlog.CustomerID) (Checkpoint, bool, error) {
	dir := s.customerDir(customer)
	seqs, err := listSeqs(dir)
	if err != nil || len(seqs) == 0 {
		return Checkpoint{}, false, err
	}
	c, err := readNamed(dir, customer, seqs[len(seqs)-1])
	if err != nil {
		return Checkpoint{}, false, err
	}
	return c, true, nil
}

func (s *FolderStore) customerDir(customer eventlog.CustomerID) string {
	sum := sha256.Sum256([]byte(customer))
	return filepath.Join(s.dir, hex.EncodeToString(sum[:]))
}

func fileName(seq uint64) string {
	return fmt.Sprintf("%0*d%s", seqDigits, seq, fileSuffix)
}

// listSeqs returns the seqs of the checkpoint files in dir, in order, skipping
// any other file (temp files start with a dot). A missing dir has none.
func listSeqs(dir string) ([]uint64, error) {
	entries, err := os.ReadDir(dir) // sorted by name, so by seq
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("checkpoint: list checkpoint folder: %w", err)
	}
	var seqs []uint64
	for _, e := range entries {
		digits, ok := strings.CutSuffix(e.Name(), fileSuffix)
		if !ok || len(digits) != seqDigits || !e.Type().IsRegular() {
			continue
		}
		seq, err := strconv.ParseUint(digits, 10, 64)
		if err != nil {
			continue
		}
		seqs = append(seqs, seq)
	}
	return seqs, nil
}

// readNamed reads customer's checkpoint file for seq in dir, refusing one
// whose contents disagree with its name or its folder.
func readNamed(dir string, customer eventlog.CustomerID, seq uint64) (Checkpoint, error) {
	c, err := readCheckpoint(filepath.Join(dir, fileName(seq)))
	if err != nil {
		return Checkpoint{}, err
	}
	if c.Customer != customer || c.Anchor.Seq != seq {
		return Checkpoint{}, fmt.Errorf("%w: %s holds seq %d of customer %q", ErrMalformed, fileName(seq), c.Anchor.Seq, c.Customer)
	}
	return c, nil
}

func readCheckpoint(path string) (Checkpoint, error) {
	f, err := os.Open(path) //nolint:gosec // a name listSeqs made, inside the store's folder
	if err != nil {
		return Checkpoint{}, fmt.Errorf("checkpoint: open checkpoint file: %w", err)
	}
	defer f.Close() //nolint:errcheck // read only; a close error cannot lose data
	b, err := io.ReadAll(io.LimitReader(f, maxFileSize+1))
	if err != nil {
		return Checkpoint{}, fmt.Errorf("checkpoint: read checkpoint file: %w", err)
	}
	if len(b) > maxFileSize {
		return Checkpoint{}, fmt.Errorf("%w: %s is over %d bytes", ErrMalformed, filepath.Base(path), maxFileSize)
	}
	c, err := UnmarshalCheckpoint(b)
	if err != nil {
		return Checkpoint{}, fmt.Errorf("%s: %w", filepath.Base(path), err)
	}
	return c, nil
}

// writeAtomic writes data to dir/name through a temp file (mode 0600) that is
// synced and renamed into place, then syncs dir so the rename is durable.
func writeAtomic(dir, name string, data []byte) error {
	f, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return fmt.Errorf("checkpoint: create temp file: %w", err)
	}
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(f.Name(), filepath.Join(dir, name))
	}
	if err != nil {
		return errors.Join(fmt.Errorf("checkpoint: write checkpoint file: %w", err), os.Remove(f.Name()))
	}
	d, err := os.Open(dir) //nolint:gosec // the store's own customer folder
	if err != nil {
		return fmt.Errorf("checkpoint: open checkpoint folder: %w", err)
	}
	if err := errors.Join(d.Sync(), d.Close()); err != nil {
		return fmt.Errorf("checkpoint: sync checkpoint folder: %w", err)
	}
	return nil
}
