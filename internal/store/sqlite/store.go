package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
)

// ErrCorrupt is returned by Read and Head for a stored row whose columns do
// not agree with its canonical body, or that cannot be decoded. It wraps
// eventlog.ErrMalformed, which the Postgres store returns for the same rows.
var ErrCorrupt = fmt.Errorf("sqlite: corrupt event row: %w", eventlog.ErrMalformed)

var _ eventlog.Importer = (*Store)(nil)

// Append implements eventlog.Store. The head check and the inserts are one
// transaction on the single write connection, so appends never interleave.
func (s *Store) Append(ctx context.Context, after eventlog.Anchor, events []eventlog.Event) error {
	if err := eventlog.CheckBatch(after, events); err != nil {
		return err
	}
	return s.inAppend(ctx, events[0].Customer, after, func(tx *sql.Tx) error { return insert(ctx, tx, events) })
}

// Import implements eventlog.Importer, in one transaction as Append does.
// SQLite writes a transaction larger than its cache to the log file beside
// the database, so memory holds one batch.
func (s *Store) Import(ctx context.Context, c eventlog.CustomerID, fill func(add func([]eventlog.Event) error) error) error {
	return s.inAppend(ctx, c, eventlog.Anchor{}, func(tx *sql.Tx) error {
		var at eventlog.Anchor
		return fill(func(events []eventlog.Event) error {
			if err := eventlog.CheckImport(c, at, events); err != nil {
				return err
			}
			at = events[len(events)-1].Anchor()
			return insert(ctx, tx, events)
		})
	})
}

// inAppend runs fn in the one write transaction, after checking that after
// is c's head, keeps what it inserted when it returns no error, and wakes
// the waiters.
func (s *Store) inAppend(ctx context.Context, c eventlog.CustomerID, after eventlog.Anchor, fn func(*sql.Tx) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.writer.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("sqlite: begin append: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // a no-op after Commit; nothing to keep otherwise
	h, err := head(ctx, tx, c)
	if err != nil {
		return err
	}
	if h != after {
		return fmt.Errorf("%w: head of %s is seq %d", eventlog.ErrConflict, c, h.Seq)
	}
	if err := fn(tx); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("sqlite: commit append: %w", err)
	}
	s.notifyMu.Lock()
	close(s.notify)
	s.notify = make(chan struct{})
	s.notifyMu.Unlock()
	return nil
}

// insert adds a checked batch in tx.
func insert(ctx context.Context, tx *sql.Tx, events []eventlog.Event) error {
	if last := events[len(events)-1].Seq; last > math.MaxInt64 {
		return fmt.Errorf("%w: seq %d is past the largest SQLite can store", eventlog.ErrInvalid, last)
	}
	stmt, err := tx.PrepareContext(ctx, "INSERT INTO events (customer, seq, hash, body) VALUES (?, ?, ?, ?)")
	if err != nil {
		return fmt.Errorf("sqlite: prepare insert: %w", err)
	}
	defer stmt.Close() //nolint:errcheck // closed with the transaction anyway
	for _, e := range events {
		if _, err := stmt.ExecContext(ctx, string(e.Customer), int64(e.Seq), e.Hash[:], e.MarshalCanonical()); err != nil { //nolint:gosec // checked above to be at most MaxInt64
			return fmt.Errorf("sqlite: insert %s seq %d: %w", e.Customer, e.Seq, err)
		}
	}
	return nil
}

// Read implements eventlog.Store.
func (s *Store) Read(ctx context.Context, c eventlog.CustomerID, from uint64, limit int) ([]eventlog.Event, error) {
	if limit <= 0 {
		return nil, fmt.Errorf("%w: read limit %d", eventlog.ErrInvalid, limit)
	}
	if from > math.MaxInt64 {
		return nil, nil // no stored seq is that large
	}
	rows, err := s.reader.QueryContext(ctx,
		"SELECT seq, hash, body FROM events WHERE customer = ? AND seq >= ? ORDER BY seq LIMIT ?",
		string(c), int64(from), limit) //nolint:gosec // checked above to be at most MaxInt64
	if err != nil {
		return nil, fmt.Errorf("sqlite: read %s: %w", c, err)
	}
	defer rows.Close() //nolint:errcheck // read only; rows.Err reports what matters
	var out []eventlog.Event
	for rows.Next() {
		var (
			seq        int64
			hash, body []byte
		)
		if err := rows.Scan(&seq, &hash, &body); err != nil {
			return nil, fmt.Errorf("sqlite: read %s: %w", c, err)
		}
		e, err := eventlog.UnmarshalCanonical(body)
		if err != nil {
			return nil, fmt.Errorf("%w: %s seq %d: %w", ErrCorrupt, c, seq, err)
		}
		if e.Customer != c || e.Seq != uint64(seq) || string(e.Hash[:]) != string(hash) { //nolint:gosec // the schema keeps seq >= 1
			return nil, fmt.Errorf("%w: %s seq %d: columns do not match the stored event", ErrCorrupt, c, seq)
		}
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("sqlite: read %s: %w", c, err)
	}
	return out, nil
}

// Head implements eventlog.Store.
func (s *Store) Head(ctx context.Context, c eventlog.CustomerID) (eventlog.Anchor, error) {
	return head(ctx, s.reader, c)
}

// Wait implements eventlog.Store. One process owns the file, so a commit by
// Append is the only way a new event appears and it wakes every waiter.
func (s *Store) Wait(ctx context.Context, c eventlog.CustomerID, after uint64) error {
	if after >= math.MaxInt64 {
		return fmt.Errorf("%w: no seq can follow %d", eventlog.ErrInvalid, after)
	}
	for {
		// Take the channel before reading the head, so an append that commits
		// in between still wakes this wait.
		s.notifyMu.Lock()
		notify := s.notify
		s.notifyMu.Unlock()
		h, err := s.Head(ctx, c)
		if err != nil {
			return err
		}
		if h.Seq > after {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-notify:
		}
	}
}

// queryRower is what head needs from a *sql.DB or a *sql.Tx.
type queryRower interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

func head(ctx context.Context, q queryRower, c eventlog.CustomerID) (eventlog.Anchor, error) {
	var (
		seq  int64
		hash []byte
	)
	err := q.QueryRowContext(ctx, "SELECT seq, hash FROM events WHERE customer = ? ORDER BY seq DESC LIMIT 1",
		string(c)).Scan(&seq, &hash)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return eventlog.Anchor{}, nil
	case err != nil:
		return eventlog.Anchor{}, fmt.Errorf("sqlite: head of %s: %w", c, err)
	case len(hash) != len(eventlog.Hash{}):
		return eventlog.Anchor{}, fmt.Errorf("%w: %s seq %d has a %d-byte hash", ErrCorrupt, c, seq, len(hash))
	}
	a := eventlog.Anchor{Seq: uint64(seq)} //nolint:gosec // the schema keeps seq >= 1
	copy(a.Hash[:], hash)
	return a, nil
}

// Customers returns the id of every customer with at least one event, in
// order. Local mode keeps every customer in one file, so the whole list can
// be read; the Postgres store's row-level security hides it from its role.
func (s *Store) Customers(ctx context.Context) ([]eventlog.CustomerID, error) {
	rows, err := s.reader.QueryContext(ctx, "SELECT DISTINCT customer FROM events ORDER BY customer")
	if err != nil {
		return nil, fmt.Errorf("sqlite: list customers: %w", err)
	}
	defer rows.Close() //nolint:errcheck // read only; rows.Err reports what matters
	var out []eventlog.CustomerID
	for rows.Next() {
		var c string
		if err := rows.Scan(&c); err != nil {
			return nil, fmt.Errorf("sqlite: list customers: %w", err)
		}
		out = append(out, eventlog.CustomerID(c))
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("sqlite: list customers: %w", err)
	}
	return out, nil
}
