package sqlite

import (
	"database/sql"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

func openTemp(t *testing.T) (*Store, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "log.db")
	s, err := Open(t.Context(), path)
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Errorf("close: %v", err)
		}
	})
	return s, path
}

func wantPerm(t *testing.T, path string, want fs.FileMode) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat %s: %v", path, err)
	}
	if got := info.Mode().Perm(); got != want {
		t.Fatalf("%s has mode %#o, want %#o", filepath.Base(path), got, want)
	}
}

func TestOpenCreatesFileForOwnerOnly(t *testing.T) {
	_, path := openTemp(t)
	wantPerm(t, path, 0o600)
	// SQLite gives the write-ahead log and its index the database file's mode.
	wantPerm(t, path+"-wal", 0o600)
	wantPerm(t, path+"-shm", 0o600)
}

func TestOpenRefusesFileOthersCanUse(t *testing.T) {
	for _, mode := range []fs.FileMode{0o640, 0o604, 0o620, 0o602} {
		path := filepath.Join(t.TempDir(), "log.db")
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(path, mode); err != nil {
			t.Fatal(err)
		}
		s, err := Open(t.Context(), path)
		if !errors.Is(err, ErrFileMode) {
			if s != nil {
				_ = s.Close()
			}
			t.Fatalf("open a file with mode %#o: got %v, want ErrFileMode", mode, err)
		}
		wantPerm(t, path, mode) // refused, not changed behind the operator's back
	}
}

func TestOpenRefusesLeftoverLogOthersCanRead(t *testing.T) {
	path := filepath.Join(t.TempDir(), "log.db")
	if err := os.WriteFile(path+"-wal", nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path+"-wal", 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(t.Context(), path); !errors.Is(err, ErrFileMode) {
		t.Fatalf("open next to a world-readable -wal file: got %v, want ErrFileMode", err)
	}
}

func TestOpenRefusesDirectory(t *testing.T) {
	if _, err := Open(t.Context(), t.TempDir()); err == nil {
		t.Fatal("opened a directory as a database")
	}
}

func TestOpenRefusesFileThatIsNotADatabase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "log.db")
	if err := os.WriteFile(path, []byte("this is not a SQLite database, just some text"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(t.Context(), path); err == nil {
		t.Fatal("opened a text file as a database")
	}
}

func TestOpenTurnsOnWALAndBusyTimeout(t *testing.T) {
	s, _ := openTemp(t)
	for _, db := range []struct {
		name string
		q    *sql.DB
	}{{"writer", s.writer}, {"reader", s.reader}} {
		var mode string
		if err := db.q.QueryRowContext(t.Context(), "PRAGMA journal_mode").Scan(&mode); err != nil {
			t.Fatal(err)
		}
		if mode != "wal" {
			t.Errorf("%s: journal mode %q, want wal", db.name, mode)
		}
		var timeout int
		if err := db.q.QueryRowContext(t.Context(), "PRAGMA busy_timeout").Scan(&timeout); err != nil {
			t.Fatal(err)
		}
		if timeout != busyTimeoutMillis {
			t.Errorf("%s: busy timeout %d ms, want %d", db.name, timeout, busyTimeoutMillis)
		}
	}
	var sync int
	if err := s.writer.QueryRowContext(t.Context(), "PRAGMA synchronous").Scan(&sync); err != nil {
		t.Fatal(err)
	}
	if sync != 2 {
		t.Errorf("writer: synchronous %d, want 2 (FULL)", sync)
	}
}

func TestReaderCannotWrite(t *testing.T) {
	s, _ := openTemp(t)
	if _, err := s.reader.ExecContext(t.Context(), "DELETE FROM events"); err == nil {
		t.Fatal("the read pool deleted rows")
	}
}

func TestReopenKeepsSchema(t *testing.T) {
	path := filepath.Join(t.TempDir(), "log.db")
	for range 2 {
		s, err := Open(t.Context(), path)
		if err != nil {
			t.Fatalf("open: %v", err)
		}
		var v int
		err = s.reader.QueryRowContext(t.Context(), "SELECT version FROM schema_version").Scan(&v)
		if cerr := s.Close(); err == nil {
			err = cerr
		}
		if err != nil || v != schemaVersion {
			t.Fatalf("schema version: got %d, %v; want %d", v, err, schemaVersion)
		}
	}
}

func TestOpenRefusesOtherSchemaVersion(t *testing.T) {
	s, path := openTemp(t)
	if _, err := s.writer.ExecContext(t.Context(), "UPDATE schema_version SET version = 2"); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(t.Context(), path); !errors.Is(err, ErrSchemaVersion) {
		t.Fatalf("open a version 2 file: got %v, want ErrSchemaVersion", err)
	}
}
