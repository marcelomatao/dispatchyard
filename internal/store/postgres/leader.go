package postgres

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// maxHolder bounds a lease holder's name.
const maxHolder = 256

// TakeLease takes the lease called name for holder, for ttl, if no one
// holds it or its lease ran out, and returns its new term and true; it
// returns false while another holds it. A holder that takes the lease
// again after it ran out gets a new term too.
func (s *Store) TakeLease(ctx context.Context, name, holder string, ttl time.Duration) (uint64, bool, error) {
	if err := checkLease(name, holder, ttl); err != nil {
		return 0, false, err
	}
	var term int64
	err := s.pool.QueryRow(ctx, "INSERT INTO "+s.leader+" (name, holder, term, expires_at)"+
		" VALUES ($1, $2, 1, now() + $3 * interval '1 millisecond')"+
		" ON CONFLICT (name) DO UPDATE SET holder = $2, term = "+s.leader+".term + 1, expires_at = now() + $3 * interval '1 millisecond'"+
		" WHERE "+s.leader+".expires_at <= now() RETURNING term", name, holder, ttl.Milliseconds()).Scan(&term)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, fmt.Errorf("postgres: take the lease %s: %w", name, err)
	}
	return uint64(term), true, nil //nolint:gosec // the column's CHECK keeps term above zero
}

// RenewLease extends holder's lease called name, of term, by ttl from now,
// and returns false when holder no longer holds it at term: it ran out, or
// another took it.
func (s *Store) RenewLease(ctx context.Context, name, holder string, term uint64, ttl time.Duration) (bool, error) {
	if err := checkLease(name, holder, ttl); err != nil {
		return false, err
	}
	tag, err := s.pool.Exec(ctx, "UPDATE "+s.leader+" SET expires_at = now() + $4 * interval '1 millisecond'"+
		" WHERE name = $1 AND holder = $2 AND term = $3 AND expires_at > now()", name, holder, int64(term), ttl.Milliseconds()) //nolint:gosec // terms stay far below 2^63
	if err != nil {
		return false, fmt.Errorf("postgres: renew the lease %s: %w", name, err)
	}
	return tag.RowsAffected() == 1, nil
}

func checkLease(name, holder string, ttl time.Duration) error {
	if name == "" || holder == "" || len(holder) > maxHolder || ttl < time.Second {
		return errors.New("postgres: a lease needs a name, a holder of at most 256 bytes and at least a second")
	}
	return nil
}
