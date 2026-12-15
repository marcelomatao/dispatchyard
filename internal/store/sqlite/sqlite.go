// Package sqlite is the eventlog.Store for local mode: one SQLite file, owned
// by one broker process, on modernc.org/sqlite (pure Go, no cgo).
//
// The file is in write-ahead-log mode with synchronous=FULL, so a committed
// append survives a crash of the process or the machine. Writes go through a
// single connection, one at a time; reads use a separate pool of read-only
// connections and see the last committed state. The file and SQLite's -wal and
// -shm files beside it are readable and writable by their owner only.
package sqlite

import (
	"context"
	"database/sql"
	_ "embed"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"sync"

	_ "modernc.org/sqlite" // registers the "sqlite" database/sql driver
)

// ErrFileMode is returned by Open for a database file, or a -wal or -shm file
// beside it, that the group or others have any permission on.
var ErrFileMode = errors.New("sqlite: database file is open to other users")

// ErrSchemaVersion is returned by Open for a file whose schema version this
// build does not know.
var ErrSchemaVersion = errors.New("sqlite: unknown schema version")

const (
	schemaVersion = 1
	// busyTimeoutMillis is how long a statement waits for a lock held by
	// another connection before it fails with SQLITE_BUSY.
	busyTimeoutMillis = 5000
)

//go:embed schema.sql
var schemaSQL string

// Store is an eventlog.Store on one SQLite file. Use Open to make one and
// Close when done. It is safe for concurrent use.
type Store struct {
	mu     sync.Mutex // held for a whole append, so appends never interleave
	writer *sql.DB    // one connection: every write goes through it
	reader *sql.DB    // read-only connections

	notifyMu sync.Mutex
	notify   chan struct{} // closed and replaced after every committed append
}

// Open opens the SQLite log at path, creating the file with mode 0600 and its
// schema if they are missing. It refuses (ErrFileMode) an existing file that
// the group or others may use, rather than changing its mode: such a file may
// already have been read, and the operator should know that.
func Open(ctx context.Context, path string) (*Store, error) {
	path, err := filepath.Abs(filepath.Clean(path))
	if err != nil {
		return nil, fmt.Errorf("sqlite: database path: %w", err)
	}
	if err := prepareFile(path); err != nil {
		return nil, err
	}
	s := &Store{notify: make(chan struct{})}
	s.writer, err = sql.Open("sqlite", dsn(path, url.Values{
		"_journal_mode": {"WAL"},
		"_synchronous":  {"FULL"},
		"_txlock":       {"immediate"},
	}))
	if err == nil {
		s.writer.SetMaxOpenConns(1)
		s.reader, err = sql.Open("sqlite", dsn(path, url.Values{"_query_only": {"1"}}))
	}
	if err == nil {
		err = s.createSchema(ctx)
	}
	if err == nil {
		// Read a page now, so a file that is not a database fails here.
		err = s.reader.PingContext(ctx)
	}
	if err != nil {
		return nil, errors.Join(fmt.Errorf("sqlite: open %s: %w", path, err), s.Close())
	}
	return s, nil
}

// Close closes the database. The Store may not be used afterwards.
func (s *Store) Close() error {
	var errs []error
	for _, db := range []*sql.DB{s.writer, s.reader} {
		if db != nil {
			errs = append(errs, db.Close())
		}
	}
	return errors.Join(errs...)
}

func (s *Store) createSchema(ctx context.Context) error {
	tx, err := s.writer.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // a no-op after Commit; nothing to keep otherwise
	if _, err := tx.ExecContext(ctx, schemaSQL); err != nil {
		return fmt.Errorf("create schema: %w", err)
	}
	var v int
	if err := tx.QueryRowContext(ctx, "SELECT version FROM schema_version").Scan(&v); err != nil {
		return fmt.Errorf("read schema version: %w", err)
	}
	if v != schemaVersion {
		return fmt.Errorf("%w: the file has version %d, this build knows %d", ErrSchemaVersion, v, schemaVersion)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit schema: %w", err)
	}
	return nil
}

// prepareFile creates the database file with mode 0600 if it is missing, and
// checks that it and any -wal or -shm file are regular files only their owner
// may use. SQLite creates the -wal and -shm files with the database's mode.
func prepareFile(path string) error {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600) //nolint:gosec // the operator names the database file
	switch {
	case err == nil:
		if err := f.Close(); err != nil {
			return fmt.Errorf("sqlite: create %s: %w", path, err)
		}
	case !errors.Is(err, fs.ErrExist):
		return fmt.Errorf("sqlite: create %s: %w", path, err)
	}
	for _, p := range []string{path, path + "-wal", path + "-shm"} {
		info, err := os.Stat(p)
		switch {
		case errors.Is(err, fs.ErrNotExist) && p != path:
			continue
		case err != nil:
			return fmt.Errorf("sqlite: %w", err)
		case !info.Mode().IsRegular():
			return fmt.Errorf("sqlite: %s is not a regular file", p)
		case info.Mode().Perm()&0o077 != 0:
			return fmt.Errorf("%w: %s has mode %#o; run chmod 600 on it", ErrFileMode, p, info.Mode().Perm())
		}
	}
	return nil
}

// dsn returns the driver's name for the file at path: a file: URI, so that no
// character in the path can be read as a parameter, with a busy timeout on
// every connection plus the given parameters.
func dsn(path string, params url.Values) string {
	params.Set("_busy_timeout", strconv.Itoa(busyTimeoutMillis))
	return (&url.URL{Scheme: "file", Path: filepath.ToSlash(path), RawQuery: params.Encode()}).String()
}
