//go:build integration

package postgres

import (
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/eventlog/storetest"
)

func TestIntegrationConformance(t *testing.T) {
	storetest.Run(t, func(t *testing.T) eventlog.Store {
		f := newFixture(t)
		f.setup(t)
		return f.store(t)
	})
}

func TestIntegrationNewRefusesOtherVersion(t *testing.T) {
	f := newFixture(t)
	f.setup(t)
	f.exec(t, f.super, "INSERT INTO "+ident(f.schema)+".schema_version VALUES ($1)", Version+1)
	if s, err := New(t.Context(), f.pool(t, f.app), f.schema); err == nil {
		s.Close()
		t.Fatalf("New on a schema at version %d succeeded", Version+1)
	}
}

// A row whose canonical bytes do not match its key is reported, not returned.
func TestIntegrationReadRefusesMismatchedRow(t *testing.T) {
	f := newFixture(t)
	f.setup(t)
	s := f.store(t)
	events := storetest.Events("acme", eventlog.Anchor{}, 2)
	if err := s.Append(t.Context(), eventlog.Anchor{}, events); err != nil {
		t.Fatal(err)
	}
	f.exec(t, f.super, "UPDATE "+ident(f.schema)+".events SET body = $1 WHERE seq = 1", events[1].MarshalCanonical())
	if _, err := s.Read(t.Context(), "acme", 1, 10); !errors.Is(err, eventlog.ErrMalformed) {
		t.Fatalf("read over a swapped row: got %v, want ErrMalformed", err)
	}
}

// pool opens a pool as role, closed when the test ends.
func (f *fixture) pool(t testing.TB, role string) *pgxpool.Pool {
	t.Helper()
	pool, err := pgxpool.NewWithConfig(t.Context(), f.config(t, role))
	if err != nil {
		t.Fatalf("pool as %s: %v", role, err)
	}
	t.Cleanup(pool.Close)
	return pool
}

// store opens a Store as the app role, closed when the test ends.
func (f *fixture) store(t testing.TB) *Store {
	t.Helper()
	s, err := New(t.Context(), f.pool(t, f.app), f.schema)
	if err != nil {
		t.Fatalf("new store: %v", err)
	}
	t.Cleanup(s.Close)
	return s
}
