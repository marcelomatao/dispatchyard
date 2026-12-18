//go:build integration

package cli

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/marcelomatao/dispatchyard/internal/store/postgres"
)

// emptySchema makes a schema of its own, owned by an owner role, and an app
// role, and returns the schema, the app role and the owner's and the app
// role's DSNs. All of it is dropped when the test ends.
func emptySchema(t *testing.T) (schema, app, ownerDSN, appDSN string) {
	t.Helper()
	dsn := os.Getenv(testDSNEnv)
	if dsn == "" {
		if os.Getenv("CI") == "true" {
			t.Fatalf("%s is not set; CI must provide a Postgres", testDSNEnv)
		}
		t.Skipf("%s is not set; run `make pg-up` and `eval \"$(make -s pg-env)\"` to run the Postgres tests", testDSNEnv)
	}
	super, err := pgx.Connect(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	suffix := hex.EncodeToString(b)
	schema, owner, app := "dy_mig_"+suffix, "dy_mig_owner_"+suffix, "dy_mig_app_"+suffix
	id := func(s string) string { return pgx.Identifier{s}.Sanitize() }
	t.Cleanup(func() {
		ctx := context.Background()
		for _, sql := range []string{"DROP SCHEMA IF EXISTS " + id(schema) + " CASCADE",
			"DROP ROLE IF EXISTS " + id(app), "DROP ROLE IF EXISTS " + id(owner)} {
			if _, err := super.Exec(ctx, sql); err != nil {
				t.Errorf("clean up: %s: %v", sql, err)
			}
		}
		_ = super.Close(ctx)
	})
	for _, sql := range []string{"CREATE ROLE " + id(owner) + " LOGIN PASSWORD 'test'",
		"CREATE ROLE " + id(app) + " LOGIN PASSWORD 'test'",
		"CREATE SCHEMA " + id(schema) + " AUTHORIZATION " + id(owner)} {
		if _, err := super.Exec(t.Context(), sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	as := func(role string) string {
		cfg, err := pgx.ParseConfig(dsn)
		if err != nil {
			t.Fatal(err)
		}
		return "postgres://" + role + ":test@" + cfg.Host + ":" + strconv.Itoa(int(cfg.Port)) + "/" + cfg.Database + "?sslmode=disable"
	}
	return schema, app, as(owner), as(app)
}

// migrate runs `dispatchyard migrate` with the DSN in a private file.
func migrate(t *testing.T, schema, app, dsn string) (int, string) {
	t.Helper()
	file := filepath.Join(t.TempDir(), "dsn")
	if err := os.WriteFile(file, []byte(dsn+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(dsnEnv, "")
	var stdout, stderr bytes.Buffer
	code := Run(t.Context(), []string{"migrate", "--postgres-schema", schema, "--app-role", app,
		"--postgres-dsn-file", file}, "dev", &stdout, &stderr)
	return code, stdout.String() + stderr.String()
}

// migrate, run as the owner, sets the schema up for the app role, which
// the store then opens; run again it changes nothing.
func TestIntegrationMigrateSetsUpTheSchema(t *testing.T) {
	schema, app, ownerDSN, appDSN := emptySchema(t)
	for range 2 {
		if code, out := migrate(t, schema, app, ownerDSN); code != 0 || !strings.Contains(out, "version") {
			t.Fatalf("migrate: exit %d:\n%s", code, out)
		}
	}
	pool, err := pgxpool.New(t.Context(), appDSN)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	store, err := postgres.New(t.Context(), pool, schema)
	if err != nil {
		t.Fatalf("the app role cannot open the store migrate set up: %v", err)
	}
	store.Close()
}

// migrate refuses to run as the app role, which must never own the tables
// that row-level security binds it by.
func TestIntegrationMigrateRefusesTheAppRole(t *testing.T) {
	schema, app, _, appDSN := emptySchema(t)
	code, out := migrate(t, schema, app, appDSN)
	if code != 1 || !strings.Contains(out, "app role") || strings.Contains(out, ":test@") {
		t.Fatalf("migrate as the app role: exit %d, want 1 naming the app role, without the DSN:\n%s", code, out)
	}
}
