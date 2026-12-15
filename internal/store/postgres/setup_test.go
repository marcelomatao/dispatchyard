//go:build integration

package postgres

import (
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
	f.exec(t, f.super, "UPDATE "+ident(f.schema)+".schema_version SET version = 2")
	err := Setup(t.Context(), f.connect(t, f.owner), f.schema, f.app)
	if err == nil || !strings.Contains(err.Error(), "version 2") {
		t.Fatalf("setup over version 2: got %v, want a version error", err)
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
