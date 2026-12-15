package views

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
)

// ErrCorruptSnapshot is returned by DirSnapshots.Get for a snapshot file that
// is damaged, cut short or filed under another customer.
var ErrCorruptSnapshot = errors.New("views: corrupt snapshot file")

// snapshotMagic starts every snapshot file and names the file layout's version.
const snapshotMagic = "DYS1"

// DirSnapshots is a SnapshotStore that keeps one file per customer in a
// directory. A file is written to a temp file, synced and renamed over the
// old one, so a crash leaves either the old snapshot or the new one, never a
// mix; a temp file a crash leaves behind is never read. Files are named after
// a hash of the customer id, so no id can name a path outside the directory.
// Snapshots are not secret beyond what the log is, but they hold customer
// state, so files are mode 0600. It is safe for concurrent use by one process.
type DirSnapshots struct {
	dir string
}

var _ SnapshotStore = (*DirSnapshots)(nil)

// NewDirSnapshots returns a DirSnapshots in dir, making it with mode 0700 if it
// does not exist.
func NewDirSnapshots(dir string) (*DirSnapshots, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("views: make snapshot dir: %w", err)
	}
	return &DirSnapshots{dir: dir}, nil
}

// Put writes s as its customer's latest snapshot, replacing the file before it.
func (d *DirSnapshots) Put(_ context.Context, s Snapshot) error {
	path := d.path(s.Customer)
	tmp, err := os.CreateTemp(d.dir, "."+filepath.Base(path)+".tmp-*") // mode 0600
	if err != nil {
		return fmt.Errorf("views: snapshot temp file: %w", err)
	}
	_, err = tmp.Write(encodeSnapshot(s))
	if err == nil {
		err = tmp.Sync()
	}
	err = errors.Join(err, tmp.Close())
	if err == nil {
		// No sync of the directory: a rename lost in a power cut only means
		// the older snapshot is used, and the log replays the rest.
		err = os.Rename(tmp.Name(), path)
	}
	if err != nil {
		return fmt.Errorf("views: write snapshot of %q: %w", s.Customer, errors.Join(err, os.Remove(tmp.Name())))
	}
	return nil
}

// Get reads the customer's latest snapshot.
func (d *DirSnapshots) Get(_ context.Context, customer eventlog.CustomerID) (Snapshot, error) {
	b, err := os.ReadFile(d.path(customer))
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return Snapshot{}, fmt.Errorf("%w for %q", ErrNoSnapshot, customer)
	case err != nil:
		return Snapshot{}, fmt.Errorf("views: read snapshot of %q: %w", customer, err)
	}
	s, err := decodeSnapshot(b)
	if err == nil && s.Customer != customer {
		err = fmt.Errorf("%w: file of %q holds a snapshot of %q", ErrCorruptSnapshot, customer, s.Customer)
	}
	if err != nil {
		return Snapshot{}, err
	}
	return s, nil
}

func (d *DirSnapshots) path(customer eventlog.CustomerID) string {
	sum := sha256.Sum256([]byte(customer))
	return filepath.Join(d.dir, hex.EncodeToString(sum[:])+".snap")
}

// encodeSnapshot lays out a snapshot file: the magic, the format, the
// length-prefixed customer, the anchor, the length-prefixed view, then a
// SHA-256 of everything before it.
func encodeSnapshot(s Snapshot) []byte {
	b := make([]byte, 0, 96+len(s.Customer)+len(s.View))
	b = append(b, snapshotMagic...)
	b = binary.BigEndian.AppendUint32(b, s.Format)
	b = appendBytes(b, []byte(s.Customer))
	b = binary.BigEndian.AppendUint64(b, s.Anchor.Seq)
	b = append(b, s.Anchor.Hash[:]...)
	b = appendBytes(b, s.View)
	sum := sha256.Sum256(b)
	return append(b, sum[:]...)
}

func decodeSnapshot(b []byte) (Snapshot, error) {
	corrupt := fmt.Errorf("%w: damaged or cut short", ErrCorruptSnapshot)
	if len(b) < len(snapshotMagic)+sha256.Size {
		return Snapshot{}, corrupt
	}
	body, sum := b[:len(b)-sha256.Size], b[len(b)-sha256.Size:]
	if want := sha256.Sum256(body); !bytes.Equal(sum, want[:]) || string(body[:4]) != snapshotMagic {
		return Snapshot{}, corrupt
	}
	r := bytes.NewReader(body[len(snapshotMagic):])
	var s Snapshot
	var customer []byte
	err := errors.Join(
		binary.Read(r, binary.BigEndian, &s.Format),
		readBytes(r, &customer),
		binary.Read(r, binary.BigEndian, &s.Anchor.Seq),
		binary.Read(r, binary.BigEndian, &s.Anchor.Hash),
		readBytes(r, &s.View),
	)
	if err != nil || r.Len() != 0 {
		return Snapshot{}, corrupt
	}
	s.Customer = eventlog.CustomerID(customer)
	return s, nil
}

func appendBytes(b, v []byte) []byte {
	b = binary.BigEndian.AppendUint32(b, uint32(len(v))) //nolint:gosec // a view's snapshot is far below 4 GiB
	return append(b, v...)
}

// readBytes reads a length-prefixed field; a length past the end is an error.
func readBytes(r *bytes.Reader, v *[]byte) error {
	var n uint32
	if err := binary.Read(r, binary.BigEndian, &n); err != nil {
		return err
	}
	if int64(n) > int64(r.Len()) {
		return errors.New("field runs past the end")
	}
	if n > 0 {
		*v = make([]byte, n)
		_, err := r.Read(*v)
		return err
	}
	return nil
}
