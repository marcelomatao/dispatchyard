//go:build integration

package postgres

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5"

	"github.com/marcelomatao/dispatchyard/internal/eventlog/storetest"
	"github.com/marcelomatao/dispatchyard/internal/migrate"
)

func embedded(t *testing.T) []migrate.Migration {
	t.Helper()
	m, err := migrate.Load(migrationFiles, migrationDir)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// versions returns the versions recorded in schema, none when it has no
// version table.
func (f *fixture) versions(t *testing.T, schema string) []int {
	t.Helper()
	var exists bool
	if err := f.super.QueryRow(t.Context(), "SELECT to_regclass($1) IS NOT NULL", ident(schema)+".schema_version").Scan(&exists); err != nil {
		t.Fatal(err)
	}
	if !exists {
		return nil
	}
	rows, err := f.super.Query(t.Context(), "SELECT version FROM "+ident(schema)+".schema_version ORDER BY version")
	if err != nil {
		t.Fatal(err)
	}
	v, err := pgx.CollectRows(rows, pgx.RowTo[int])
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// upTo returns 1, 2, ... n.
func upTo(n int) []int {
	var v []int
	for i := 1; i <= n; i++ {
		v = append(v, i)
	}
	return v
}

// use opens a store as the app role and appends an event, so the schema is
// not only at the right version but works.
func (f *fixture) use(t *testing.T) {
	t.Helper()
	s := f.store(t)
	head, err := s.Head(t.Context(), "acme")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Append(t.Context(), head, storetest.Events("acme", head, 1)); err != nil {
		t.Fatalf("append: %v", err)
	}
}

// A schema at any earlier version, from none on, is moved to Version by
// Setup. A new migration is covered with no change here.
func TestIntegrationUpgradeFromEachEarlierVersion(t *testing.T) {
	all := embedded(t)
	for v := 0; v < len(all); v++ {
		t.Run(all[v].Name, func(t *testing.T) {
			f := newFixture(t)
			if err := setup(t.Context(), f.connect(t, f.owner), f.schema, f.app, all[:v]); err != nil {
				t.Fatalf("migrate to version %d: %v", v, err)
			}
			if got := f.versions(t, f.schema); !reflect.DeepEqual(got, upTo(v)) {
				t.Fatalf("versions %v, want %v", got, upTo(v))
			}
			f.setup(t)
			if got := f.versions(t, f.schema); !reflect.DeepEqual(got, upTo(Version)) {
				t.Fatalf("versions after setup %v, want %v", got, upTo(Version))
			}
			f.use(t)
		})
	}
}

// catalog describes schema's tables as Postgres records them: columns,
// constraints, indexes, row-level security, policies and grants, with the
// schema's own name taken out.
func (f *fixture) catalog(t *testing.T, schema string) []string {
	t.Helper()
	rows, err := f.super.Query(t.Context(), `
		SELECT 'column ' || table_name || '.' || column_name || ' ' || data_type || ' ' || is_nullable || ' ' ||
		       coalesce(column_default, '') || ' ' || ordinal_position
		  FROM information_schema.columns WHERE table_schema = $1
		UNION ALL
		SELECT 'constraint ' || c.relname || '.' || k.conname || ' ' || pg_get_constraintdef(k.oid)
		  FROM pg_constraint k JOIN pg_class c ON c.oid = k.conrelid WHERE c.relnamespace = $1::regnamespace
		UNION ALL
		SELECT 'index ' || indexname || ' ' || indexdef FROM pg_indexes WHERE schemaname = $1
		UNION ALL
		SELECT 'table ' || relname || ' ' || relkind::text || ' rls=' || relrowsecurity || ' force=' || relforcerowsecurity ||
		       ' owner=' || pg_get_userbyid(relowner)
		  FROM pg_class WHERE relnamespace = $1::regnamespace
		UNION ALL
		SELECT 'policy ' || tablename || '.' || policyname || ' ' || permissive || ' ' || array_to_string(roles, ',') ||
		       ' ' || cmd || ' ' || coalesce(qual, '') || ' ' || coalesce(with_check, '')
		  FROM pg_policies WHERE schemaname = $1
		UNION ALL
		SELECT 'grant ' || table_name || ' ' || grantee || ' ' || privilege_type
		  FROM information_schema.role_table_grants WHERE table_schema = $1
		UNION ALL
		SELECT 'schema usage ' || r.rolname FROM pg_roles r
		 WHERE has_schema_privilege(r.oid, $1, 'USAGE') AND NOT r.rolsuper
		ORDER BY 1`, schema)
	if err != nil {
		t.Fatal(err)
	}
	lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	for i := range lines {
		lines[i] = strings.ReplaceAll(lines[i], schema, "SCHEMA")
	}
	return lines
}

// A schema Setup made before migrations is at version 1, with the very
// schema migration 1 makes.
func TestIntegrationSchemaFromBeforeMigrationsIsVersion1(t *testing.T) {
	f := newFixture(t)
	old, err := os.ReadFile(filepath.Join("testdata", "schema_v1.sql"))
	if err != nil {
		t.Fatal(err)
	}
	owner := f.connect(t, f.owner)
	sql := strings.NewReplacer("{{schema}}", ident(f.schema), "{{app}}", ident(f.app)).Replace(string(old))
	f.exec(t, owner, sql)

	fresh := f.schema + "_new"
	t.Cleanup(func() {
		if _, err := f.super.Exec(context.Background(), "DROP SCHEMA IF EXISTS "+ident(fresh)+" CASCADE"); err != nil {
			t.Errorf("clean up: %v", err)
		}
	})
	f.exec(t, f.super, "CREATE SCHEMA "+ident(fresh)+" AUTHORIZATION "+ident(f.owner))
	if err := setup(t.Context(), owner, fresh, f.app, embedded(t)[:1]); err != nil {
		t.Fatal(err)
	}
	got, want := f.catalog(t, f.schema), f.catalog(t, fresh)
	if len(got) == 0 || !reflect.DeepEqual(got, want) {
		t.Fatalf("the schema before migrations differs from migration 1:\n got %q\nwant %q", got, want)
	}

	f.setup(t)
	if got := f.versions(t, f.schema); !reflect.DeepEqual(got, upTo(Version)) {
		t.Fatalf("versions after setup %v, want %v", got, upTo(Version))
	}
	f.use(t)
}

// Two test-only versions after the build's own show an upgrade runs and is
// recorded, and a failing one after it leaves the schema where it was with
// none of its changes.
func TestIntegrationMigrationsAreAppliedAndRecordedOneByOne(t *testing.T) {
	extra, broken := Version+1, Version+2
	fsys := fstest.MapFS{}
	for _, m := range embedded(t) {
		fsys["m/"+m.Name] = &fstest.MapFile{Data: []byte(m.SQL)}
	}
	fsys[fmt.Sprintf("m/%04d_extra.sql", extra)] = &fstest.MapFile{
		Data: []byte("CREATE TABLE {{schema}}.extra (x int); INSERT INTO {{schema}}.extra VALUES (2);")}
	fsys[fmt.Sprintf("m/%04d_broken.sql", broken)] = &fstest.MapFile{
		Data: []byte("CREATE TABLE {{schema}}.more (x int); INSERT INTO {{schema}}.nowhere VALUES (3);")}
	set, err := migrate.Load(fsys, "m")
	if err != nil {
		t.Fatal(err)
	}
	f := newFixture(t)
	owner := f.connect(t, f.owner)
	if err := setup(t.Context(), owner, f.schema, f.app, set[:Version]); err != nil {
		t.Fatal(err)
	}
	if err := setup(t.Context(), owner, f.schema, f.app, set[:extra]); err != nil {
		t.Fatalf("migrate from %d to %d: %v", Version, extra, err)
	}
	var x int
	if err := f.super.QueryRow(t.Context(), "SELECT x FROM "+ident(f.schema)+".extra").Scan(&x); err != nil || x != 2 {
		t.Fatalf("after migration %d: extra holds %d, %v; want 2", extra, x, err)
	}
	if got := f.versions(t, f.schema); !reflect.DeepEqual(got, upTo(extra)) {
		t.Fatalf("versions %v, want %v", got, upTo(extra))
	}

	err = setup(t.Context(), owner, f.schema, f.app, set)
	if err == nil || !strings.Contains(err.Error(), fmt.Sprintf("%04d_broken.sql", broken)) {
		t.Fatalf("a failing migration %d: got %v, want an error naming it", broken, err)
	}
	if got := f.versions(t, f.schema); !reflect.DeepEqual(got, upTo(extra)) {
		t.Fatalf("versions after a failed migration %d: %v, want %v", broken, got, upTo(extra))
	}
	var exists bool
	if err := f.super.QueryRow(t.Context(), "SELECT to_regclass($1) IS NOT NULL", ident(f.schema)+".more").Scan(&exists); err != nil || exists {
		t.Fatalf("the failed migration's table is left behind: %v, %v", exists, err)
	}

	// This build knows up to Version only: Setup and New refuse a later
	// one, by name.
	err = Setup(t.Context(), owner, f.schema, f.app)
	if err == nil || !strings.Contains(err.Error(), fmt.Sprintf("version %d", extra)) ||
		!strings.Contains(err.Error(), fmt.Sprintf("version %d", Version)) {
		t.Fatalf("setup on a schema at version %d: got %v, want an error naming versions %d and %d",
			extra, err, extra, Version)
	}
	if s, err := New(t.Context(), f.pool(t, f.app), f.schema); err == nil {
		s.Close()
		t.Fatalf("New on a schema at version %d succeeded", extra)
	}
}
