// Package postgres is the eventlog.Store for cluster mode, on Postgres.
//
// Two roles take part. The owner role runs Setup, which creates the tables;
// the app role is the one the store connects as, and it may only read and
// append events, so an UPDATE or DELETE of the log is refused by the database
// itself, not only by this code.
package postgres

import (
	"context"
	_ "embed" // schema.sql
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
)

// Version is the schema version this build reads and writes.
const Version = 1

//go:embed schema.sql
var schemaSQL string

// Setup creates the store's tables in schema, which must already exist, and
// grants appRole what the store needs. Run it connected as the role that is to
// own the tables, never as appRole. When the schema is already set up at
// Version it does nothing.
func Setup(ctx context.Context, conn *pgx.Conn, schema, appRole string) (err error) {
	if schema == "" || appRole == "" {
		return errors.New("postgres: setup needs a schema and an app role")
	}
	tx, err := conn.Begin(ctx)
	if err != nil {
		return fmt.Errorf("postgres: setup: %w", err)
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, rollback(ctx, tx))
		}
	}()
	// Two setups at once would both see no tables; the second waits here.
	if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtextextended($1, 0))",
		"dispatchyard setup "+schema); err != nil {
		return fmt.Errorf("postgres: setup lock: %w", err)
	}
	q := pgx.Identifier{schema}.Sanitize()
	var exists bool
	if err := tx.QueryRow(ctx, "SELECT to_regclass($1) IS NOT NULL", q+".schema_version").Scan(&exists); err != nil {
		return fmt.Errorf("postgres: setup: %w", err)
	}
	if exists {
		if err := checkVersion(ctx, tx, q); err != nil {
			return err
		}
	} else {
		sql := strings.NewReplacer("{{schema}}", q, "{{app}}", pgx.Identifier{appRole}.Sanitize()).Replace(schemaSQL)
		if _, err := tx.Exec(ctx, sql); err != nil {
			return fmt.Errorf("postgres: create schema %s: %w", q, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("postgres: setup commit: %w", err)
	}
	return nil
}

// checkVersion returns an error unless the schema is at Version.
func checkVersion(ctx context.Context, tx pgx.Tx, quotedSchema string) error {
	var v int
	if err := tx.QueryRow(ctx, "SELECT max(version) FROM "+quotedSchema+".schema_version").Scan(&v); err != nil {
		return fmt.Errorf("postgres: read schema version: %w", err)
	}
	if v != Version {
		return fmt.Errorf("postgres: schema %s is at version %d, this build needs %d", quotedSchema, v, Version)
	}
	return nil
}

func rollback(ctx context.Context, tx pgx.Tx) error {
	if err := tx.Rollback(context.WithoutCancel(ctx)); err != nil && !errors.Is(err, pgx.ErrTxClosed) {
		return fmt.Errorf("postgres: rollback: %w", err)
	}
	return nil
}
