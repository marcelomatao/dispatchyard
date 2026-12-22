package postgres

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/marcelomatao/dispatchyard/internal/identity/oidc"
)

// SessionStore is the Postgres oidc.Store: people's sign-in sessions in the
// sessions table Setup made, so every broker of a cluster sees the same
// ones and a restart keeps them. Make one with NewSessionStore, connected
// as the app role.
type SessionStore struct {
	pool     *pgxpool.Pool
	sessions string // the sessions table, quoted
	now      func() time.Time
}

var _ oidc.Store = (*SessionStore)(nil)

// sessionReadColumns are the sessions table's columns but its key, in the
// order the queries read and write them, and sessionColumns all of them.
const (
	sessionReadColumns = "subject, issuer, email, email_verified, groups, " +
		"auth_time, created, last_seen, expires_at, form_token"
	sessionColumns = "key, " + sessionReadColumns
)

// NewSessionStore returns a store on the sessions table in schema, which
// must be at Version. It reads the time from now; nil means time.Now. The
// caller keeps the pool.
func NewSessionStore(ctx context.Context, pool *pgxpool.Pool, schema string, now func() time.Time) (*SessionStore, error) {
	q := pgx.Identifier{schema}.Sanitize()
	var v int
	if err := pool.QueryRow(ctx, "SELECT max(version) FROM "+q+".schema_version").Scan(&v); err != nil {
		return nil, fmt.Errorf("postgres: read schema version of %s: %w", q, err)
	}
	if v != Version {
		return nil, fmt.Errorf("postgres: schema %s is at version %d, this build needs %d", q, v, Version)
	}
	if now == nil {
		now = time.Now
	}
	return &SessionStore{pool: pool, sessions: q + ".sessions", now: now}, nil
}

// PutSession adds or replaces the session at key. It first clears the
// sessions that have expired, so the table holds the live ones only.
func (s *SessionStore) PutSession(ctx context.Context, key string, sess oidc.Session) error {
	if _, err := s.pool.Exec(ctx, "DELETE FROM "+s.sessions+" WHERE expires_at <= $1", s.now()); err != nil {
		return fmt.Errorf("postgres: clear expired sessions: %w", err)
	}
	groups := sess.Groups
	if groups == nil {
		groups = []string{}
	}
	_, err := s.pool.Exec(ctx, "INSERT INTO "+s.sessions+" ("+sessionColumns+")"+
		" VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)"+
		" ON CONFLICT (key) DO UPDATE SET subject = $2, issuer = $3, email = $4, email_verified = $5,"+
		" groups = $6, auth_time = $7, created = $8, last_seen = $9, expires_at = $10, form_token = $11",
		key, sess.Subject, sess.Issuer, sess.Email, sess.EmailVerified, groups,
		sess.AuthTime, sess.Created, sess.LastSeen, sess.ExpiresAt, sess.FormToken)
	if err != nil {
		return fmt.Errorf("postgres: put session: %w", err)
	}
	return nil
}

// Session returns the live session at key, or oidc.ErrNotFound.
func (s *SessionStore) Session(ctx context.Context, key string) (oidc.Session, error) {
	var sess oidc.Session
	err := s.pool.QueryRow(ctx, "SELECT "+sessionReadColumns+" FROM "+s.sessions+
		" WHERE key = $1 AND expires_at > $2", key, s.now()).Scan(
		&sess.Subject, &sess.Issuer, &sess.Email, &sess.EmailVerified, &sess.Groups,
		&sess.AuthTime, &sess.Created, &sess.LastSeen, &sess.ExpiresAt, &sess.FormToken)
	if errors.Is(err, pgx.ErrNoRows) {
		return oidc.Session{}, oidc.ErrNotFound
	}
	if err != nil {
		return oidc.Session{}, fmt.Errorf("postgres: read session: %w", err)
	}
	return sess, nil
}

// TouchSession sets the LastSeen and ExpiresAt of the live session at key,
// or returns oidc.ErrNotFound, so a request that ends after a sign-out
// cannot bring the session back.
func (s *SessionStore) TouchSession(ctx context.Context, key string, lastSeen, expiresAt time.Time) error {
	tag, err := s.pool.Exec(ctx, "UPDATE "+s.sessions+" SET last_seen = $2, expires_at = $3"+
		" WHERE key = $1 AND expires_at > $4", key, lastSeen, expiresAt, s.now())
	if err != nil {
		return fmt.Errorf("postgres: touch session: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return oidc.ErrNotFound
	}
	return nil
}

// DeleteSession removes the session at key, if there is one.
func (s *SessionStore) DeleteSession(ctx context.Context, key string) error {
	if _, err := s.pool.Exec(ctx, "DELETE FROM "+s.sessions+" WHERE key = $1", key); err != nil {
		return fmt.Errorf("postgres: delete session: %w", err)
	}
	return nil
}
