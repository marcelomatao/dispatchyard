//go:build integration

package sqlite

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"testing"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/verify/verifytest"
)

// FuzzIntegrationTamper damages rows of a SQLite file directly and checks
// that verify names the first damaged event.
func FuzzIntegrationTamper(f *testing.F) {
	path := filepath.Join(f.TempDir(), "log.db")
	s, err := Open(f.Context(), path)
	if err != nil {
		f.Fatalf("open %s: %v", path, err)
	}
	f.Cleanup(func() {
		if err := s.Close(); err != nil {
			f.Errorf("close: %v", err)
		}
	})
	verifytest.Fuzz(f, s, tamperer{db: s.writer})
}

// tamperer changes rows through the store's own write connection, as anyone
// who can open the file could.
type tamperer struct{ db *sql.DB }

// shift is added to seqs while they move, so no two rows ever share a key.
const shift = 1 << 40

func (tm tamperer) FlipBodyByte(ctx context.Context, c eventlog.CustomerID, seq uint64, offset int, mask byte) error {
	var body []byte
	if err := tm.db.QueryRowContext(ctx, "SELECT body FROM events WHERE customer = ? AND seq = ?",
		string(c), int64(seq)).Scan(&body); err != nil { //nolint:gosec // a small test seq
		return err
	}
	body[offset] ^= mask
	return tm.exec(ctx, "UPDATE events SET body = ? WHERE customer = ? AND seq = ?", body, string(c), int64(seq)) //nolint:gosec // a small test seq
}

func (tm tamperer) Delete(ctx context.Context, c eventlog.CustomerID, seq uint64) error {
	return tm.exec(ctx, "DELETE FROM events WHERE customer = ? AND seq = ?", string(c), int64(seq)) //nolint:gosec // a small test seq
}

func (tm tamperer) SwapSeqs(ctx context.Context, c eventlog.CustomerID, a, b uint64) error {
	for _, move := range [][2]int64{{int64(a), shift}, {int64(b), int64(a)}, {shift, int64(b)}} { //nolint:gosec // small test seqs
		if err := tm.exec(ctx, "UPDATE events SET seq = ? WHERE customer = ? AND seq = ?", move[1], string(c), move[0]); err != nil {
			return err
		}
	}
	return nil
}

func (tm tamperer) Insert(ctx context.Context, c eventlog.CustomerID, e eventlog.Event) error {
	at := int64(e.Seq) //nolint:gosec // a small test seq
	if err := tm.exec(ctx, "UPDATE events SET seq = seq + ? WHERE customer = ? AND seq >= ?", shift, string(c), at); err != nil {
		return err
	}
	if err := tm.exec(ctx, "UPDATE events SET seq = seq - ? + 1 WHERE customer = ? AND seq >= ?", shift, string(c), shift); err != nil {
		return err
	}
	return tm.exec(ctx, "INSERT INTO events (customer, seq, hash, body) VALUES (?, ?, ?, ?)",
		string(c), at, e.Hash[:], e.MarshalCanonical())
}

func (tm tamperer) exec(ctx context.Context, query string, args ...any) error {
	res, err := tm.db.ExecContext(ctx, query, args...)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return fmt.Errorf("%s: changed no row", query)
	}
	return nil
}
