package postgres

import (
	"context"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/leader"
)

// customerSetting is the transaction setting that names the customer whose
// rows a transaction may see and write; the row-level security policy reads it.
const customerSetting = "dispatchyard.customer"

// Store is the Postgres eventlog.Store. Make one with New, connected as the
// app role, and stop it with Close.
type Store struct {
	pool   *pgxpool.Pool
	schema string // the schema name as given
	events string // the events table, quoted
	leader string // the leader table, quoted

	l    *listener
	stop context.CancelFunc
	done chan struct{}
}

var _ eventlog.Importer = (*Store)(nil)

// New returns a store on the tables Setup made in schema. It checks the
// schema version and starts the connection that listens for appends. The
// caller keeps the pool and closes it after Close.
func New(ctx context.Context, pool *pgxpool.Pool, schema string) (*Store, error) {
	q := pgx.Identifier{schema}.Sanitize()
	var v int
	if err := pool.QueryRow(ctx, "SELECT max(version) FROM "+q+".schema_version").Scan(&v); err != nil {
		return nil, fmt.Errorf("postgres: read schema version of %s: %w", q, err)
	}
	if v != Version {
		return nil, fmt.Errorf("postgres: schema %s is at version %d, this build needs %d", q, v, Version)
	}
	if err := checkBoundByPolicy(ctx, pool, q+".events"); err != nil {
		return nil, err
	}
	// The listener outlives New's context; Close stops it.
	lctx, stop := context.WithCancel(context.WithoutCancel(ctx))
	s := &Store{
		pool:   pool,
		schema: schema,
		events: q + ".events",
		leader: q + ".leader",
		l:      newListener(pool.Config().ConnConfig, schema),
		stop:   stop,
		done:   make(chan struct{}),
	}
	go func() {
		defer close(s.done)
		s.l.run(lctx)
	}()
	return s, nil
}

// Close stops the listening connection and waits for it to end.
func (s *Store) Close() {
	s.stop()
	<-s.done
}

// Append implements eventlog.Store, in one transaction: lock the customer's
// log, check its head is after, insert the batch and notify waiters.
func (s *Store) Append(ctx context.Context, after eventlog.Anchor, events []eventlog.Event) error {
	return s.append(ctx, after, events, nil)
}

// Import implements eventlog.Importer, in one transaction as Append does,
// with one INSERT for each batch.
func (s *Store) Import(ctx context.Context, c eventlog.CustomerID, fill func(add func([]eventlog.Event) error) error) error {
	return s.inAppend(ctx, c, eventlog.Anchor{}, nil, func(tx pgx.Tx) error {
		var at eventlog.Anchor
		return fill(func(events []eventlog.Event) error {
			if err := eventlog.CheckImport(c, at, events); err != nil {
				return err
			}
			cols, err := newColumns(events)
			if err != nil {
				return err
			}
			at = events[len(events)-1].Anchor()
			return s.insert(ctx, tx, cols)
		})
	})
}

// AppendFenced implements leader.FencedAppender: it appends as Append
// does, in a transaction that first checks f's lease is held at f's term
// and has not run out, or returns leader.ErrFenced. The check holds the
// lease's row, so a broker taking the lease waits for the append to end.
func (s *Store) AppendFenced(ctx context.Context, after eventlog.Anchor, events []eventlog.Event, f leader.Fence) error {
	return s.append(ctx, after, events, &f)
}

func (s *Store) append(ctx context.Context, after eventlog.Anchor, events []eventlog.Event, f *leader.Fence) error {
	if err := eventlog.CheckBatch(after, events); err != nil {
		return err
	}
	cols, err := newColumns(events)
	if err != nil {
		return err
	}
	return s.inAppend(ctx, events[0].Customer, after, f, func(tx pgx.Tx) error { return s.insert(ctx, tx, cols) })
}

// inAppend runs fn in a transaction that locks c's log and has checked that
// f, unless nil, is held and that after is the log's head, and then notifies
// the waiters.
func (s *Store) inAppend(ctx context.Context, c eventlog.CustomerID, after eventlog.Anchor, f *leader.Fence, fn func(pgx.Tx) error) error {
	err := s.inTx(ctx, c, func(tx pgx.Tx) error {
		if f != nil {
			var held bool
			err := tx.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM "+s.leader+" WHERE name = $1 AND term = $2"+
				" AND expires_at > now() FOR SHARE)", f.Name, int64(f.Term)).Scan(&held) //nolint:gosec // terms stay far below 2^63
			if err != nil {
				return err
			}
			if !held {
				return leader.ErrFenced
			}
		}
		// Writers to one customer queue here; the primary key catches any that do not.
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtextextended($1, 0))", s.schema+"/"+string(c)); err != nil {
			return err
		}
		head, err := s.head(ctx, tx, c)
		if err != nil {
			return err
		}
		if head != after {
			return fmt.Errorf("%w: head of %s is seq %d", eventlog.ErrConflict, c, head.Seq)
		}
		if err := fn(tx); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, "SELECT pg_notify($1, $2)", s.schema, notifyKey(c))
		return err
	})
	if pgErr := (*pgconn.PgError)(nil); errors.As(err, &pgErr) && pgErr.Code == "23505" {
		return fmt.Errorf("%w: %s already has an event after seq %d", eventlog.ErrConflict, c, after.Seq)
	}
	if err != nil && !errors.Is(err, eventlog.ErrConflict) && !errors.Is(err, leader.ErrFenced) {
		return fmt.Errorf("postgres: append to %s: %w", c, err)
	}
	return err
}

// insert adds a checked batch in tx: one INSERT of arrays, not COPY, because
// COPY FROM refuses tables with row-level security.
func (s *Store) insert(ctx context.Context, tx pgx.Tx, cols *columns) error {
	_, err := tx.Exec(ctx, "INSERT INTO "+s.events+" (customer, seq, id, type, time, hash, body)"+
		" SELECT * FROM unnest($1::text[], $2::bigint[], $3::text[], $4::text[], $5::timestamptz[], $6::bytea[], $7::bytea[])",
		cols.customer, cols.seq, cols.id, cols.typ, cols.time, cols.hash, cols.body)
	return err
}

// Read implements eventlog.Store.
func (s *Store) Read(ctx context.Context, c eventlog.CustomerID, from uint64, limit int) ([]eventlog.Event, error) {
	if limit <= 0 {
		return nil, fmt.Errorf("%w: read limit %d", eventlog.ErrInvalid, limit)
	}
	if from > math.MaxInt64 {
		return nil, nil
	}
	var out []eventlog.Event
	err := s.inTx(ctx, c, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, "SELECT seq, body FROM "+s.events+
			" WHERE customer = $1 AND seq >= $2 ORDER BY seq LIMIT $3", string(c), int64(from), limit) //nolint:gosec // from checked against MaxInt64 above
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var seq int64
			var body []byte
			if err := rows.Scan(&seq, &body); err != nil {
				return err
			}
			e, err := eventlog.UnmarshalCanonical(body)
			if err != nil {
				return err
			}
			if e.Customer != c || int64(e.Seq) != seq { //nolint:gosec // a seq above MaxInt64 differs either way
				return fmt.Errorf("%w: row seq %d holds %s seq %d", eventlog.ErrMalformed, seq, e.Customer, e.Seq)
			}
			out = append(out, e)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, fmt.Errorf("postgres: read %s from %d: %w", c, from, err)
	}
	return out, nil
}

// Head implements eventlog.Store.
func (s *Store) Head(ctx context.Context, c eventlog.CustomerID) (eventlog.Anchor, error) {
	var head eventlog.Anchor
	err := s.inTx(ctx, c, func(tx pgx.Tx) (err error) {
		head, err = s.head(ctx, tx, c)
		return err
	})
	if err != nil {
		return eventlog.Anchor{}, fmt.Errorf("postgres: head of %s: %w", c, err)
	}
	return head, nil
}

// Wait implements eventlog.Store.
func (s *Store) Wait(ctx context.Context, c eventlog.CustomerID, after uint64) error {
	wake, unsubscribe := s.l.subscribe(c)
	defer unsubscribe()
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		head, err := s.Head(ctx, c)
		if err != nil {
			return err
		}
		if head.Seq > after {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-wake:
		}
	}
}

// columns holds a batch as one slice per column, for an INSERT of arrays.
type columns struct {
	customer, id, typ []string
	seq               []int64
	time              []time.Time
	hash, body        [][]byte
}

func newColumns(events []eventlog.Event) (*columns, error) {
	n := len(events)
	if last := events[n-1].Seq; last > math.MaxInt64 {
		return nil, fmt.Errorf("%w: seq %d does not fit in a bigint", eventlog.ErrInvalid, last)
	}
	c := &columns{
		customer: make([]string, 0, n), id: make([]string, 0, n), typ: make([]string, 0, n),
		seq: make([]int64, 0, n), time: make([]time.Time, 0, n),
		hash: make([][]byte, 0, n), body: make([][]byte, 0, n),
	}
	for _, e := range events {
		c.customer = append(c.customer, string(e.Customer))
		c.seq = append(c.seq, int64(e.Seq)) //nolint:gosec // the last one, the largest, is checked above
		c.id = append(c.id, e.ID)
		c.typ = append(c.typ, e.Type)
		c.time = append(c.time, e.Time)
		c.hash = append(c.hash, e.Hash[:])
		c.body = append(c.body, e.MarshalCanonical())
	}
	return c, nil
}

// inTx runs fn in a transaction that names customer c, so row-level security
// lets it see and write c's rows and no others'.
func (s *Store) inTx(ctx context.Context, c eventlog.CustomerID, fn func(pgx.Tx) error) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT set_config($1, $2, true)", customerSetting, string(c)); err != nil {
			return err
		}
		return fn(tx)
	})
}

// checkBoundByPolicy returns an error unless the connected role is bound by
// the events table's row-level security: not a superuser, without BYPASSRLS,
// and not the table's owner nor a member of it, since the owner may turn the
// policy off.
func checkBoundByPolicy(ctx context.Context, pool *pgxpool.Pool, events string) error {
	var role string
	var above bool
	err := pool.QueryRow(ctx, `SELECT r.rolname, r.rolsuper OR r.rolbypassrls OR pg_has_role(r.oid, c.relowner, 'MEMBER')
		FROM pg_roles r, pg_class c WHERE r.rolname = current_user AND c.oid = to_regclass($1)`, events).Scan(&role, &above)
	if err != nil {
		return fmt.Errorf("postgres: check the store's role: %w", err)
	}
	if above {
		return fmt.Errorf("postgres: role %q owns %s or bypasses row-level security; connect as the app role", role, events)
	}
	return nil
}

func (s *Store) head(ctx context.Context, tx pgx.Tx, c eventlog.CustomerID) (eventlog.Anchor, error) {
	var seq int64
	var hash []byte
	err := tx.QueryRow(ctx, "SELECT seq, hash FROM "+s.events+
		" WHERE customer = $1 ORDER BY seq DESC LIMIT 1", string(c)).Scan(&seq, &hash)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return eventlog.Anchor{}, nil
	case err != nil:
		return eventlog.Anchor{}, err
	case len(hash) != len(eventlog.Hash{}):
		return eventlog.Anchor{}, fmt.Errorf("%w: seq %d has a %d-byte hash", eventlog.ErrMalformed, seq, len(hash))
	}
	a := eventlog.Anchor{Seq: uint64(seq)} //nolint:gosec // the table's check keeps seq at 1 or more
	copy(a.Hash[:], hash)
	return a, nil
}
