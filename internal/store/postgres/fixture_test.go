//go:build integration

package postgres

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"os"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

const dsnEnv = "DISPATCHYARD_TEST_POSTGRES_DSN"

// fixture is one test's own corner of the test Postgres: an owner role, an
// app role and a schema owned by the owner, all with a random suffix, dropped
// when the test ends.
type fixture struct {
	super      *pgx.Conn
	superDSN   string
	schema     string
	owner, app string
}

// newFixture creates the roles and the schema through the superuser DSN in
// DISPATCHYARD_TEST_POSTGRES_DSN. Without it the test skips, or fails in CI.
func newFixture(t testing.TB) *fixture {
	t.Helper()
	dsn := os.Getenv(dsnEnv)
	if dsn == "" {
		if os.Getenv("CI") == "true" {
			t.Fatalf("%s is not set; CI must provide a Postgres", dsnEnv)
		}
		t.Skipf("%s is not set; run `make pg-up` and `eval \"$(make -s pg-env)\"` to run the Postgres tests", dsnEnv)
	}
	ctx := t.Context()
	super, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatalf("connect as superuser: %v", err)
	}
	suffix := make([]byte, 6)
	_, _ = rand.Read(suffix)
	f := &fixture{
		super:    super,
		superDSN: dsn,
		schema:   "dy_" + hex.EncodeToString(suffix),
		owner:    "dy_owner_" + hex.EncodeToString(suffix),
		app:      "dy_app_" + hex.EncodeToString(suffix),
	}
	t.Cleanup(func() {
		ctx := context.Background()
		for _, sql := range []string{
			"DROP SCHEMA IF EXISTS " + ident(f.schema) + " CASCADE",
			"DROP ROLE IF EXISTS " + ident(f.app),
			"DROP ROLE IF EXISTS " + ident(f.owner),
		} {
			if _, err := super.Exec(ctx, sql); err != nil {
				t.Errorf("clean up: %s: %v", sql, err)
			}
		}
		_ = super.Close(ctx)
	})
	for _, sql := range []string{
		"CREATE ROLE " + ident(f.owner) + " LOGIN PASSWORD 'test'",
		"CREATE ROLE " + ident(f.app) + " LOGIN PASSWORD 'test'",
		"CREATE SCHEMA " + ident(f.schema) + " AUTHORIZATION " + ident(f.owner),
	} {
		f.exec(t, super, sql)
	}
	return f
}

func ident(s string) string { return pgx.Identifier{s}.Sanitize() }

// config returns a pool config that connects as role.
func (f *fixture) config(t testing.TB, role string) *pgxpool.Config {
	t.Helper()
	cfg, err := pgxpool.ParseConfig(f.superDSN)
	if err != nil {
		t.Fatalf("parse %s: %v", dsnEnv, err)
	}
	cfg.ConnConfig.User, cfg.ConnConfig.Password = role, "test"
	return cfg
}

// connect opens a single connection as role, closed when the test ends.
func (f *fixture) connect(t testing.TB, role string) *pgx.Conn {
	t.Helper()
	conn, err := pgx.ConnectConfig(t.Context(), f.config(t, role).ConnConfig)
	if err != nil {
		t.Fatalf("connect as %s: %v", role, err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	return conn
}

// setup runs Setup as the owner role.
func (f *fixture) setup(t testing.TB) {
	t.Helper()
	if err := Setup(t.Context(), f.connect(t, f.owner), f.schema, f.app); err != nil {
		t.Fatalf("setup: %v", err)
	}
}

func (f *fixture) exec(t testing.TB, conn *pgx.Conn, sql string, args ...any) {
	t.Helper()
	if _, err := conn.Exec(t.Context(), sql, args...); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

// wantRefused fails unless err is Postgres refusing for want of a privilege.
func wantRefused(t *testing.T, what string, err error) {
	t.Helper()
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "42501" {
		t.Fatalf("%s: got %v, want Postgres to refuse it (SQLSTATE 42501)", what, err)
	}
}
