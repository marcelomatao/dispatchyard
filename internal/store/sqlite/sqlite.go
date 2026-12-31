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
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"sync"

	_ "modernc.org/sqlite" // registers the "sqlite" database/sql driver

	"github.com/marcelomatao/dispatchyard/internal/migrate"
)

// ErrFileMode is returned by Open for a database file, or a -wal or -shm file
// beside it, that the group or others have any permission on.
var ErrFileMode = errors.New("sqlite: database file is open to other users")

// ErrSchemaVersion is returned by Open for a file whose schema version is
// newer than this build knows.
var ErrSchemaVersion = errors.New("sqlite: unknown schema version")

const (
	// schemaVersion is the version the embedded migrations reach.
	schemaVersion = 1
	// migrationDir holds the migrations, 0001_name.sql and on.
	migrationDir = "migrations"
	// busyTimeoutMillis is how long a statement waits for a lock held by
	// another connection before it fails with SQLITE_BUSY.
	busyTimeoutMillis = 5000
)

// migrationFiles are the schema migrations, built into the binary.
//
//go:embed migrations/*.sql
var migrationFiles embed.FS

// Store is an eventlog.Store on one SQLite file. Use Open to make one and
// Close when done. It is safe for concurrent use.
type Store struct {
	mu     sync.Mutex // held for a whole append, so appends never interleave
	writer *sql.DB    // one connection: every write goes through it
	reader *sql.DB    // read-only connections
	dir    string     // the folder OpenCopy made for the file, if it did

	notifyMu sync.Mutex
	notify   chan struct{} // closed and replaced after every committed append
}

// Open opens the SQLite log at path, creating the file with mode 0600 if it is
// missing, and moves its schema to the current version, one migration at a
// time. It refuses (ErrSchemaVersion) a file at a newer version. It refuses (ErrFileMode) an existing file that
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
		err = migrateFile(ctx, s.writer)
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

// Close closes the database, and removes the copy that OpenCopy made. The
// Store may not be used afterwards.
func (s *Store) Close() error {
	var errs []error
	for _, db := range []*sql.DB{s.writer, s.reader} {
		if db != nil {
			errs = append(errs, db.Close())
		}
	}
	if s.dir != "" {
		errs = append(errs, os.RemoveAll(s.dir))
	}
	return errors.Join(errs...)
}

// migrateFile applies the embedded migrations the file does not have yet.
func migrateFile(ctx context.Context, db *sql.DB) error {
	migrations, err := migrate.Load(migrationFiles, migrationDir)
	if err != nil {
		return err
	}
	return applyMigrations(ctx, db, migrations)
}

// applyMigrations brings the file to the last of migrations, which must run
// from version 1 with no gap, as migrate.Load returns them, applying each
// one it lacks in its own transaction and recording its version there, so a
// failed migration leaves the file at the version before it. It refuses a
// file at a version newer than the last of migrations.
func applyMigrations(ctx context.Context, db *sql.DB, migrations []migrate.Migration) error {
	for {
		done, err := applyNext(ctx, db, migrations)
		if err != nil || done {
			return err
		}
	}
}

// applyNext applies the migration after the file's version, if any, and
// reports whether the file is now at the last version.
func applyNext(ctx context.Context, db *sql.DB, migrations []migrate.Migration) (done bool, err error) {
	tx, err := db.BeginTx(ctx, nil) // the write connection takes the write lock at once
	if err != nil {
		return false, fmt.Errorf("begin migration: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // a no-op after Commit; nothing to keep otherwise
	v, err := version(ctx, tx)
	switch {
	case err != nil:
		return false, err
	case v > len(migrations):
		return false, fmt.Errorf("%w: the file is at version %d, newer than this build's version %d; "+
			"run a newer dispatchyard", ErrSchemaVersion, v, len(migrations))
	case v == len(migrations):
		return true, nil
	}
	m := migrations[v]
	if _, err := tx.ExecContext(ctx, m.SQL); err != nil {
		return false, fmt.Errorf("migration %s: %w", m.Name, err)
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO schema_version (id, version) VALUES (1, ?)"+
		" ON CONFLICT (id) DO UPDATE SET version = excluded.version", m.Version); err != nil {
		return false, fmt.Errorf("record migration %s: %w", m.Name, err)
	}
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("commit migration %s: %w", m.Name, err)
	}
	return false, nil
}

// version returns the file's schema version, 0 for a file with no schema.
func version(ctx context.Context, q queryRower) (int, error) {
	var n int
	if err := q.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_schema WHERE type = 'table' AND name = 'schema_version'").Scan(&n); err != nil {
		return 0, fmt.Errorf("read schema version: %w", err)
	}
	if n == 0 {
		return 0, nil
	}
	var v int
	if err := q.QueryRowContext(ctx, "SELECT version FROM schema_version").Scan(&v); err != nil {
		return 0, fmt.Errorf("read schema version: %w", err)
	}
	return v, nil
}

// prepareFile creates the database file with mode 0600 if it is missing, and
// checks it with the ones beside it as checkFiles does. SQLite creates the -wal and -shm files with the database's mode.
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
	return checkFiles(path)
}

// checkFiles checks that the database file and any -wal or -shm file are
// regular files only their owner may use.
func checkFiles(path string) error {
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
