//go:build integration

package cli

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/eventlog/storetest"
	"github.com/marcelomatao/dispatchyard/internal/store/postgres"
)

const testDSNEnv = "DISPATCHYARD_TEST_POSTGRES_DSN"

// postgresLog sets up a schema of its own with an owner and an app role,
// writes 5 events for acme as the app role, and returns the superuser
// connection, the schema and the app role's DSN. All of it is dropped when
// the test ends.
func postgresLog(t *testing.T) (super *pgx.Conn, schema, appDSN string) {
	t.Helper()
	dsn := os.Getenv(testDSNEnv)
	if dsn == "" {
		if os.Getenv("CI") == "true" {
			t.Fatalf("%s is not set; CI must provide a Postgres", testDSNEnv)
		}
		t.Skipf("%s is not set; run `make pg-up` and `eval \"$(make -s pg-env)\"` to run the Postgres tests", testDSNEnv)
	}
	ctx := t.Context()
	super, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	suffix := hex.EncodeToString(b)
	schema, owner, app := "dy_cli_"+suffix, "dy_cli_owner_"+suffix, "dy_cli_app_"+suffix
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
		if _, err := super.Exec(ctx, sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	cfg.User, cfg.Password = owner, "test"
	ownerConn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer ownerConn.Close(ctx) //nolint:errcheck // test setup
	if err := postgres.Setup(ctx, ownerConn, schema, app); err != nil {
		t.Fatal(err)
	}

	appCfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	appCfg.ConnConfig.User, appCfg.ConnConfig.Password = app, "test"
	pool, err := pgxpool.NewWithConfig(ctx, appCfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	s, err := postgres.New(ctx, pool, schema)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.Append(ctx, eventlog.Anchor{}, storetest.Events("acme", eventlog.Anchor{}, 5)); err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatalf("%s is not a URL: %v", testDSNEnv, err)
	}
	u.User = url.UserPassword(app, "test")
	return super, schema, u.String()
}

func TestIntegrationLogVerifyPostgres(t *testing.T) {
	super, schema, appDSN := postgresLog(t)
	t.Setenv(dsnEnv, appDSN)
	args := []string{"ctl", "log", "verify", "--postgres-schema", schema, "--customer", "acme"}
	code, stdout, stderr := runCLI(t, args...)
	if code != 0 || stdout != "customer \"acme\": sound, 5 events\n" {
		t.Fatalf("exit %d, stdout %q, stderr %q; want 0 and one sound line", code, stdout, stderr)
	}

	// The same through a DSN file, with the variable unset.
	t.Setenv(dsnEnv, "")
	file := filepath.Join(t.TempDir(), "dsn")
	if err := os.WriteFile(file, []byte(appDSN+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, stdout, stderr := runCLI(t, append(args, "--postgres-dsn-file", file)...); code != 0 {
		t.Fatalf("with a DSN file: exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}

	// Only the superuser can change a row; verify names it.
	e := storetest.Events("acme", eventlog.Anchor{}, 5)[3]
	e.Subject = "rewritten"
	if _, err := super.Exec(t.Context(), "UPDATE "+pgx.Identifier{schema}.Sanitize()+".events SET body = $1 WHERE seq = 4",
		e.MarshalCanonical()); err != nil {
		t.Fatal(err)
	}
	code, stdout, stderr = runCLI(t, append(args, "--postgres-dsn-file", file)...)
	if code != 1 || !strings.HasPrefix(stdout, "customer \"acme\": broken at seq 4: ") {
		t.Fatalf("exit %d, stdout %q, stderr %q; want 1 and the break at seq 4", code, stdout, stderr)
	}
}
