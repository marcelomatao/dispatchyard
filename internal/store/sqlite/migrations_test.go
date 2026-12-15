//go:build integration

package sqlite

import (
	"database/sql"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/marcelomatao/dispatchyard/internal/eventlog/storetest"
	"github.com/marcelomatao/dispatchyard/internal/migrate"
)

// rawDB opens path with the driver alone, as the store's write connection
// is opened, so a test can shape a file the store has not touched.
func rawDB(t *testing.T, path string) *sql.DB {
	t.Helper()
	if err := prepareFile(path); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", dsn(path, url.Values{"_txlock": {"immediate"}}))
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func embedded(t *testing.T) []migrate.Migration {
	t.Helper()
	m, err := migrate.Load(migrationFiles, migrationDir)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func fileVersion(t *testing.T, db *sql.DB) int {
	t.Helper()
	v, err := version(t.Context(), db)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// schemaOf returns the file's tables and indexes as SQLite records them.
func schemaOf(t *testing.T, db *sql.DB) []string {
	t.Helper()
	rows, err := db.QueryContext(t.Context(), "SELECT type, name, coalesce(sql, '') FROM sqlite_schema ORDER BY type, name")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close() //nolint:errcheck // test read
	var out []string
	for rows.Next() {
		var typ, name, text string
		if err := rows.Scan(&typ, &name, &text); err != nil {
			t.Fatal(err)
		}
		out = append(out, typ+" "+name+": "+text)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// openAndUse opens path with the store and appends and reads an event, so
// the file is not only at the right version but works.
func openAndUse(t *testing.T, path string) {
	t.Helper()
	s, err := Open(t.Context(), path)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer s.Close() //nolint:errcheck // test cleanup
	if v := fileVersion(t, s.reader); v != schemaVersion {
		t.Fatalf("version after open %d, want %d", v, schemaVersion)
	}
	head, err := s.Head(t.Context(), "acme")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Append(t.Context(), head, storetest.Events("acme", head, 1)); err != nil {
		t.Fatalf("append after open: %v", err)
	}
}

func TestIntegrationEmbeddedMigrationsReachTheSchemaVersion(t *testing.T) {
	if v := migrate.Latest(embedded(t)); v != schemaVersion {
		t.Fatalf("the embedded migrations reach version %d, the store says %d", v, schemaVersion)
	}
}

// A file at any earlier version, from an empty one on, is moved to the
// current version on open. A new migration is covered with no change here.
func TestIntegrationUpgradeFromEachEarlierVersion(t *testing.T) {
	all := embedded(t)
	for v := 0; v < len(all); v++ {
		t.Run(all[v].Name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "log.db")
			db := rawDB(t, path)
			if err := applyMigrations(t.Context(), db, all[:v]); err != nil {
				t.Fatalf("migrate to version %d: %v", v, err)
			}
			if got := fileVersion(t, db); got != v {
				t.Fatalf("file at version %d, want %d", got, v)
			}
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
			openAndUse(t, path)
		})
	}
}

// A file the store made before migrations existed is at version 1, with the
// very schema migration 1 makes.
func TestIntegrationFileFromBeforeMigrationsIsVersion1(t *testing.T) {
	old, err := os.ReadFile(filepath.Join("testdata", "schema_v1.sql"))
	if err != nil {
		t.Fatal(err)
	}
	oldPath := filepath.Join(t.TempDir(), "old.db")
	oldDB := rawDB(t, oldPath)
	if _, err := oldDB.ExecContext(t.Context(), string(old)); err != nil {
		t.Fatal(err)
	}
	newDB := rawDB(t, filepath.Join(t.TempDir(), "new.db"))
	if err := applyMigrations(t.Context(), newDB, embedded(t)[:1]); err != nil {
		t.Fatal(err)
	}
	if got, want := schemaOf(t, oldDB), schemaOf(t, newDB); !reflect.DeepEqual(got, want) {
		t.Fatalf("the schema before migrations differs from migration 1:\n got %q\nwant %q", got, want)
	}
	if v := fileVersion(t, oldDB); v != 1 {
		t.Fatalf("a file from before migrations is at version %d, want 1", v)
	}
	if err := oldDB.Close(); err != nil {
		t.Fatal(err)
	}
	openAndUse(t, oldPath)
}

// A test-only version 2 shows an upgrade runs and is recorded, and a failing
// version 3 leaves the file at version 2 with none of its changes.
func TestIntegrationMigrationsAreAppliedAndRecordedOneByOne(t *testing.T) {
	fsys := fstest.MapFS{
		"m/0001_events.sql": {Data: []byte(embedded(t)[0].SQL)},
		"m/0002_extra.sql":  {Data: []byte("CREATE TABLE extra (x INTEGER) STRICT; INSERT INTO extra VALUES (2);")},
		"m/0003_broken.sql": {Data: []byte("CREATE TABLE more (x INTEGER) STRICT; INSERT INTO nowhere VALUES (3);")},
	}
	set, err := migrate.Load(fsys, "m")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "log.db")
	db := rawDB(t, path)
	if err := applyMigrations(t.Context(), db, set[:1]); err != nil {
		t.Fatal(err)
	}
	if err := applyMigrations(t.Context(), db, set[:2]); err != nil {
		t.Fatalf("migrate from 1 to 2: %v", err)
	}
	var x int
	if err := db.QueryRowContext(t.Context(), "SELECT x FROM extra").Scan(&x); err != nil || x != 2 || fileVersion(t, db) != 2 {
		t.Fatalf("after migration 2: extra holds %d (%v), version %d; want 2 and 2", x, err, fileVersion(t, db))
	}

	if err := applyMigrations(t.Context(), db, set); err == nil || !strings.Contains(err.Error(), "0003_broken.sql") {
		t.Fatalf("a failing migration 3: got %v, want an error naming it", err)
	}
	if v := fileVersion(t, db); v != 2 {
		t.Fatalf("after a failed migration 3 the file is at version %d, want 2", v)
	}
	var n int
	if err := db.QueryRowContext(t.Context(), "SELECT count(*) FROM sqlite_schema WHERE name = 'more'").Scan(&n); err != nil || n != 0 {
		t.Fatalf("the failed migration's table is left behind: %d, %v", n, err)
	}

	// This build knows version 1 only: a file at version 2 is refused, by name.
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	_, err = Open(t.Context(), path)
	if !errors.Is(err, ErrSchemaVersion) || !strings.Contains(err.Error(), "version 2") || !strings.Contains(err.Error(), "version 1") {
		t.Fatalf("open a file at version 2: got %v, want ErrSchemaVersion naming versions 2 and 1", err)
	}
	if v := fileVersion(t, rawDB(t, path)); v != 2 {
		t.Fatalf("the refused open left the file at version %d, want 2", v)
	}
}
