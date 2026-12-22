//go:build integration

package postgres

import (
	"strconv"
	"strings"
	"testing"
)

func TestIntegrationSetupIsIdempotent(t *testing.T) {
	f := newFixture(t)
	f.setup(t)
	f.setup(t)
	var v int
	if err := f.super.QueryRow(t.Context(), "SELECT max(version) FROM "+ident(f.schema)+".schema_version").Scan(&v); err != nil || v != Version {
		t.Fatalf("schema version: got %d, %v; want %d", v, err, Version)
	}
}

func TestIntegrationSetupRefusesOtherVersion(t *testing.T) {
	f := newFixture(t)
	f.setup(t)
	newer := strconv.Itoa(Version + 1)
	f.exec(t, f.super, "INSERT INTO "+ident(f.schema)+".schema_version VALUES ("+newer+")")
	err := Setup(t.Context(), f.connect(t, f.owner), f.schema, f.app)
	if err == nil || !strings.Contains(err.Error(), "version "+newer) {
		t.Fatalf("setup over version %s: got %v, want a version error", newer, err)
	}
}

// The app role may not change or remove events: the database refuses, so a
// bug or an attacker in the broker cannot rewrite the log.
func TestIntegrationAppRoleCannotChangeEvents(t *testing.T) {
	f := newFixture(t)
	f.setup(t)
	app := f.connect(t, f.app)
	events := ident(f.schema) + ".events"
	if _, err := app.Exec(t.Context(), "SELECT count(*) FROM "+events); err != nil {
		t.Fatalf("the app role cannot read events: %v", err)
	}
	// UPDATE, DELETE and TRUNCATE are not granted; DROP and ALTER need the owner.
	for sql, why := range map[string]string{
		"UPDATE " + events + " SET type = 'forged'":                     "permission denied",
		"DELETE FROM " + events:                                         "permission denied",
		"TRUNCATE " + events:                                            "permission denied",
		"UPDATE " + ident(f.schema) + ".schema_version SET version = 2": "permission denied",
		"DROP TABLE " + events:                                          "must be owner",
		"ALTER TABLE " + events + " DISABLE ROW LEVEL SECURITY":         "must be owner",
	} {
		_, err := app.Exec(t.Context(), sql)
		wantRefused(t, sql, err)
		if !strings.Contains(err.Error(), why) {
			t.Fatalf("%s: got %v, want %q", sql, err, why)
		}
	}
}

// The app role starts, reads, touches and ends sessions, and nothing more
// on their table: changing or dropping the table needs the owner.
func TestIntegrationAppRoleKeepsSessions(t *testing.T) {
	f := newFixture(t)
	f.setup(t)
	app := f.connect(t, f.app)
	sessions := ident(f.schema) + ".sessions"
	key := strings.Repeat("ab", 32)
	for _, sql := range []string{
		"INSERT INTO " + sessions + " VALUES ('" + key + "', 'sub', 'https://id.example.test', '', false, '{}', now(), now(), now(), now(), 'f')",
		"SELECT count(*) FROM " + sessions,
		"UPDATE " + sessions + " SET last_seen = now()",
		"DELETE FROM " + sessions,
	} {
		f.exec(t, app, sql)
	}
	for sql, why := range map[string]string{
		"TRUNCATE " + sessions:                         "permission denied",
		"DROP TABLE " + sessions:                       "must be owner",
		"ALTER TABLE " + sessions + " DROP COLUMN key": "must be owner",
	} {
		_, err := app.Exec(t.Context(), sql)
		wantRefused(t, sql, err)
		if !strings.Contains(err.Error(), why) {
			t.Fatalf("%s: got %v, want %q", sql, err, why)
		}
	}
	// A key that is not a SHA-256 in hex, such as a cookie's own value, is refused.
	if _, err := app.Exec(t.Context(), "INSERT INTO "+sessions+" VALUES ('raw-cookie-value', 'sub', 'iss', '', false, '{}', now(), now(), now(), now(), 'f')"); err == nil {
		t.Error("the sessions table took a key that is not 64 hex digits")
	}
}
