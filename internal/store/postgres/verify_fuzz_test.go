//go:build integration

package postgres

import (
	"context"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/verify/verifytest"
)

// FuzzIntegrationTamper damages rows of the events table directly and checks
// that verify, reading as the app role, names the first damaged event. The
// app role cannot change a row (TestIntegrationAppRoleCannotChangeEvents), so
// the damage is done as the superuser, which row-level security does not bind.
func FuzzIntegrationTamper(f *testing.F) {
	fx := newFixture(f)
	fx.setup(f)
	verifytest.Fuzz(f, fx.store(f), tamperer{conn: fx.super, events: ident(fx.schema) + ".events"})
}

type tamperer struct {
	conn   *pgx.Conn
	events string // the events table, quoted
}

// shift is added to seqs while they move, so no two rows ever share a key.
const shift = 1 << 40

func (tm tamperer) FlipBodyByte(ctx context.Context, c eventlog.CustomerID, seq uint64, offset int, mask byte) error {
	var body []byte
	if err := tm.conn.QueryRow(ctx, "SELECT body FROM "+tm.events+" WHERE customer = $1 AND seq = $2",
		string(c), int64(seq)).Scan(&body); err != nil { //nolint:gosec // a small test seq
		return err
	}
	body[offset] ^= mask
	return tm.exec(ctx, "UPDATE "+tm.events+" SET body = $1 WHERE customer = $2 AND seq = $3", body, string(c), int64(seq)) //nolint:gosec // a small test seq
}

func (tm tamperer) Delete(ctx context.Context, c eventlog.CustomerID, seq uint64) error {
	return tm.exec(ctx, "DELETE FROM "+tm.events+" WHERE customer = $1 AND seq = $2", string(c), int64(seq)) //nolint:gosec // a small test seq
}

func (tm tamperer) SwapSeqs(ctx context.Context, c eventlog.CustomerID, a, b uint64) error {
	for _, move := range [][2]int64{{int64(a), shift}, {int64(b), int64(a)}, {shift, int64(b)}} { //nolint:gosec // small test seqs
		if err := tm.exec(ctx, "UPDATE "+tm.events+" SET seq = $1 WHERE customer = $2 AND seq = $3", move[1], string(c), move[0]); err != nil {
			return err
		}
	}
	return nil
}

func (tm tamperer) Insert(ctx context.Context, c eventlog.CustomerID, e eventlog.Event) error {
	at := int64(e.Seq) //nolint:gosec // a small test seq
	if err := tm.exec(ctx, "UPDATE "+tm.events+" SET seq = seq + $1 WHERE customer = $2 AND seq >= $3", shift, string(c), at); err != nil {
		return err
	}
	if err := tm.exec(ctx, "UPDATE "+tm.events+" SET seq = seq - $1 + 1 WHERE customer = $2 AND seq >= $1", shift, string(c)); err != nil {
		return err
	}
	return tm.exec(ctx, "INSERT INTO "+tm.events+" (customer, seq, id, type, time, hash, body) VALUES ($1, $2, $3, $4, $5, $6, $7)",
		string(c), at, e.ID, e.Type, e.Time, e.Hash[:], e.MarshalCanonical())
}

func (tm tamperer) exec(ctx context.Context, sql string, args ...any) error {
	tag, err := tm.conn.Exec(ctx, sql, args...)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("%s: changed no row", sql)
	}
	return nil
}
