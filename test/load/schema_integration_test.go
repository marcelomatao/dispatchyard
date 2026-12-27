//go:build integration

package main

import (
	"net/url"
	"os"
	"testing"

	"github.com/jackc/pgx/v5"
)

// The roles that a run makes log in with a password of that run alone, and
// are gone after it.
func TestIntegrationTheRunsRolesAreItsOwn(t *testing.T) {
	if os.Getenv(dsnEnv) == "" {
		t.Skip(dsnEnv + " is not set")
	}
	seen := map[string]bool{}
	for range 2 {
		// The schema stays empty: true stands in for the broker's migrate.
		dsn, _, drop, err := makeSchema(t.Context(), t.TempDir(), "true")
		if err != nil {
			t.Fatal(err)
		}
		u, err := url.Parse(dsn)
		if err != nil {
			t.Fatal(err)
		}
		if p, _ := u.User.Password(); len(p) < 20 || seen[p] {
			t.Errorf("the password %q is short, or another run's", p)
		} else {
			seen[p] = true
		}
		conn, err := pgx.Connect(t.Context(), dsn)
		if err != nil {
			t.Fatal(err)
		}
		_ = conn.Close(t.Context())
		if err := drop(); err != nil {
			t.Fatal(err)
		}
		if conn, err := pgx.Connect(t.Context(), dsn); err == nil {
			_ = conn.Close(t.Context())
			t.Error("the role is there after the run")
		}
	}
}
