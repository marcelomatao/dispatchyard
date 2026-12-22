//go:build integration

package postgres

import (
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/identity/oidc"
	"github.com/marcelomatao/dispatchyard/internal/identity/oidc/storetest"
)

// sessionStore opens a SessionStore on f's schema as the app role.
func (f *fixture) sessionStore(t testing.TB, now func() time.Time) *SessionStore {
	t.Helper()
	s, err := NewSessionStore(t.Context(), f.pool(t, f.app), f.schema, now)
	if err != nil {
		t.Fatalf("new session store: %v", err)
	}
	return s
}

func TestIntegrationSessionStoreConformance(t *testing.T) {
	storetest.Run(t, func(t *testing.T, now func() time.Time) oidc.Store {
		f := newFixture(t)
		f.setup(t)
		return f.sessionStore(t, now)
	})
}

// Starting a session clears the expired ones, so the table does not grow
// with sessions no one ends.
func TestIntegrationSessionStoreClearsExpiredSessions(t *testing.T) {
	f := newFixture(t)
	f.setup(t)
	c := &storetest.Clock{}
	c.Advance(time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC).Sub(time.Time{}))
	s := f.sessionStore(t, c.Now)
	ctx := t.Context()
	for _, k := range []byte{1, 2} {
		if err := s.PutSession(ctx, storetest.Key(k), storetest.Session(c, "ada")); err != nil {
			t.Fatal(err)
		}
	}
	c.Advance(time.Hour)
	if err := s.PutSession(ctx, storetest.Key(3), storetest.Session(c, "bob")); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := f.super.QueryRow(ctx, "SELECT count(*) FROM "+ident(f.schema)+".sessions").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Errorf("the table holds %d sessions, want only the live one", n)
	}
}

func TestIntegrationNewSessionStoreRefusesOtherVersion(t *testing.T) {
	f := newFixture(t)
	if err := setup(t.Context(), f.connect(t, f.owner), f.schema, f.app, embedded(t)[:1]); err != nil {
		t.Fatal(err)
	}
	if _, err := NewSessionStore(t.Context(), f.pool(t, f.app), f.schema, nil); err == nil {
		t.Fatal("NewSessionStore on a schema at version 1 succeeded")
	}
}
