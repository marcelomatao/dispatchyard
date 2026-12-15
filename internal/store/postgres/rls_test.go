//go:build integration

package postgres

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/eventlog/storetest"
)

// TestIntegrationRowLevelSecurity runs queries with no customer filter, as the
// app role, and checks Postgres itself keeps each customer's rows apart.
func TestIntegrationRowLevelSecurity(t *testing.T) {
	f := newFixture(t)
	f.setup(t)
	s := f.store(t)
	for c, n := range map[eventlog.CustomerID]int{"acme": 2, "globex": 3} {
		if err := s.Append(t.Context(), eventlog.Anchor{}, storetest.Events(c, eventlog.Anchor{}, n)); err != nil {
			t.Fatalf("append for %s: %v", c, err)
		}
	}
	events := ident(f.schema) + ".events"
	app := f.connect(t, f.app)

	t.Run("the store's own transaction sees only its customer", func(t *testing.T) {
		var got map[string]int
		if err := s.inTx(t.Context(), "acme", func(tx pgx.Tx) (err error) {
			got, err = countByCustomer(t.Context(), tx, events)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		wantCounts(t, got, map[string]int{"acme": 2})
	})

	t.Run("a customer set by hand sees only its rows", func(t *testing.T) {
		got := inCustomerTx(t, app, "globex", func(tx pgx.Tx) (map[string]int, error) {
			return countByCustomer(t.Context(), tx, events)
		})
		wantCounts(t, got, map[string]int{"globex": 3})
	})

	t.Run("no customer set sees nothing", func(t *testing.T) {
		// Both on a connection that never set it and on one whose earlier
		// transaction did: the setting ends with the transaction.
		for _, conn := range []*pgx.Conn{f.connect(t, f.app), app} {
			got, err := countByCustomer(t.Context(), conn, events)
			if err != nil {
				t.Fatal(err)
			}
			wantCounts(t, got, map[string]int{})
		}
	})

	t.Run("writing another customer's row is refused", func(t *testing.T) {
		row := storetest.Events("globex", eventlog.Anchor{}, 1)[0]
		tx, err := app.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(context.Background()) }()
		if _, err := tx.Exec(t.Context(), "SELECT set_config($1, 'acme', true)", customerSetting); err != nil {
			t.Fatal(err)
		}
		_, err = tx.Exec(t.Context(), "INSERT INTO "+events+" (customer, seq, id, type, time, hash, body)"+
			" VALUES ('globex', 9, $1, $2, $3, $4, $5)", row.ID, row.Type, row.Time, row.Hash[:], row.MarshalCanonical())
		wantRefused(t, "insert a globex row as acme", err)
		if !strings.Contains(err.Error(), "row-level security") {
			t.Fatalf("insert a globex row as acme: got %v, want a row-level security refusal", err)
		}
	})
}

// The policy binds only roles that neither own the table nor bypass it, so
// New refuses to run as one that does.
func TestIntegrationNewRefusesRolesAboveThePolicy(t *testing.T) {
	f := newFixture(t)
	f.setup(t)
	f.exec(t, f.super, "ALTER ROLE "+ident(f.app)+" BYPASSRLS")
	for _, role := range []string{f.owner, f.app} {
		s, err := New(t.Context(), f.pool(t, role), f.schema)
		if err == nil {
			s.Close()
		}
		if err == nil || !strings.Contains(err.Error(), "bypasses row-level security") {
			t.Fatalf("New as %s: got %v, want a refusal for a role above the policy", role, err)
		}
	}
}

func countByCustomer(ctx context.Context, q interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}, table string) (map[string]int, error) {
	rows, err := q.Query(ctx, "SELECT customer, count(*) FROM "+table+" GROUP BY customer")
	if err != nil {
		return nil, err
	}
	got := map[string]int{}
	var c string
	var n int
	_, err = pgx.ForEachRow(rows, []any{&c, &n}, func() error { got[c] = n; return nil })
	return got, err
}

func inCustomerTx(t *testing.T, conn *pgx.Conn, c string, fn func(pgx.Tx) (map[string]int, error)) map[string]int {
	t.Helper()
	var got map[string]int
	if err := pgx.BeginFunc(t.Context(), conn, func(tx pgx.Tx) (err error) {
		if _, err := tx.Exec(t.Context(), "SELECT set_config($1, $2, true)", customerSetting, c); err != nil {
			return err
		}
		got, err = fn(tx)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return got
}

func wantCounts(t *testing.T, got, want map[string]int) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("rows by customer: got %v, want %v", got, want)
	}
	for c, n := range want {
		if got[c] != n {
			t.Fatalf("rows by customer: got %v, want %v", got, want)
		}
	}
}
