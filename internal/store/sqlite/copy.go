package sqlite

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
)

const (
	// copyTries is how often OpenCopy copies a file that changes meanwhile.
	copyTries = 5
	// walHeader is how long the header of a -wal file is. It is another one
	// each time SQLite starts the file over.
	walHeader = 32
)

// OpenCopy opens a copy of the SQLite log at path as it is now, and writes
// nothing to the file or beside it: SQLite itself cannot promise that for a
// file in write-ahead-log mode, even to read it. The copy is in a temporary
// folder that only its owner may use, and Close removes it. A broker may have
// the file open and write to it, but not this process: closing the files here
// would end its locks. OpenCopy refuses the files that Open refuses, and one
// that is missing.
func OpenCopy(ctx context.Context, path string) (*Store, error) {
	path, err := filepath.Abs(filepath.Clean(path))
	if err != nil {
		return nil, fmt.Errorf("sqlite: database path: %w", err)
	}
	if err := checkFiles(path); err != nil {
		return nil, err
	}
	dir, err := os.MkdirTemp("", "dispatchyard-log-")
	if err != nil {
		return nil, fmt.Errorf("sqlite: a folder for a copy of %s: %w", path, err)
	}
	var s *Store
	to := filepath.Join(dir, "log.db")
	if err = copyLog(ctx, path, to); err == nil {
		s, err = Open(ctx, to)
	}
	if err != nil {
		return nil, errors.Join(fmt.Errorf("sqlite: a copy of %s: %w", path, err), os.RemoveAll(dir))
	}
	s.dir = dir
	return s, nil
}

// copyLog copies the database at path and its -wal file to to. The two fit
// together when nothing moved from the -wal file to the database meanwhile;
// else it copies them again. What is added to the -wal file meanwhile does no
// harm: SQLite reads it up to the last whole change.
func copyLog(ctx context.Context, path, to string) error {
	for range copyTries {
		if err := ctx.Err(); err != nil {
			return err
		}
		before, err := stateOf(path)
		if err != nil {
			return err
		}
		if err := copyFile(path, to); err != nil {
			return err
		}
		if err := copyFile(path+"-wal", to+"-wal"); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		after, err := stateOf(path)
		if err != nil {
			return err
		}
		if before == after {
			return nil
		}
		if err := os.RemoveAll(to + "-wal"); err != nil {
			return err
		}
	}
	return fmt.Errorf("the file changed each of the %d times it was copied; try again", copyTries)
}

// fileState is what changes when something moves from the -wal file to the
// database.
type fileState struct {
	size, modified int64
	wal            [walHeader]byte
}

func stateOf(path string) (fileState, error) {
	info, err := os.Stat(path)
	if err != nil {
		return fileState{}, err
	}
	st := fileState{size: info.Size(), modified: info.ModTime().UnixNano()}
	f, err := os.Open(path + "-wal") //nolint:gosec // beside the file the operator names
	if errors.Is(err, fs.ErrNotExist) {
		return st, nil
	}
	if err != nil {
		return fileState{}, err
	}
	defer f.Close() //nolint:errcheck // read only
	if _, err := io.ReadFull(f, st.wal[:]); err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return fileState{}, err
	}
	return st, nil
}

// copyFile copies the file from to to, for its owner alone.
func copyFile(from, to string) error {
	in, err := os.Open(from) //nolint:gosec // the operator names the database file
	if err != nil {
		return err
	}
	defer in.Close()                                                       //nolint:errcheck // read only
	out, err := os.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600) //nolint:gosec // in a folder of our own
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	return errors.Join(err, out.Close())
}
