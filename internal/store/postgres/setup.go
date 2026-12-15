// Package postgres is the eventlog.Store for cluster mode, on Postgres.
//
// Two roles take part. The owner role runs Setup, which creates the tables;
// the app role is the one the store connects as, and it may only read and
// append events, so an UPDATE or DELETE of the log is refused by the database
// itself, not only by this code.
package postgres

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/marcelomatao/dispatchyard/internal/migrate"
)

// Version is the schema version this build reads and writes: the version
// the embedded migrations reach.
const Version = 1

// migrationDir holds the migrations, 0001_name.sql and on.
const migrationDir = "migrations"

// migrationFiles are the schema migrations, built into the binary.
//
//go:embed migrations/*.sql
var migrationFiles embed.FS

// Setup brings the store's tables in schema, which must already exist, to
// Version, and grants appRole what the store needs. Run it connected as the
// role that is to own the tables, never as appRole. It applies each migration
// the schema lacks in its own transaction, under a lock that makes a second
// Setup wait, and records its version there, so a failed migration leaves the
// schema at the version before it. It refuses a schema at a newer version;
// on a schema already at Version it does nothing.
func Setup(ctx context.Context, conn *pgx.Conn, schema, appRole string) error {
	migrations, err := migrate.Load(migrationFiles, migrationDir)
	if err != nil {
		return fmt.Errorf("postgres: %w", err)
	}
	return setup(ctx, conn, schema, appRole, migrations)
}

// setup is Setup with the migrations given, which must run from version 1
// with no gap, as migrate.Load returns them.
func setup(ctx context.Context, conn *pgx.Conn, schema, appRole string, migrations []migrate.Migration) error {
	if schema == "" || appRole == "" {
		return errors.New("postgres: setup needs a schema and an app role")
	}
	for {
		done, err := applyNext(ctx, conn, schema, appRole, migrations)
		if err != nil || done {
			return err
		}
	}
}

// applyNext applies the migration after the schema's version, if any, and
// reports whether the schema is now at the last version.
func applyNext(ctx context.Context, conn *pgx.Conn, schema, appRole string, migrations []migrate.Migration) (done bool, err error) {
	tx, err := conn.Begin(ctx)
	if err != nil {
		return false, fmt.Errorf("postgres: setup: %w", err)
	}
	defer func() {
		if err != nil || done {
			err = errors.Join(err, rollback(ctx, tx))
		}
	}()
	// Two setups at once would both apply the same migration; the second waits here.
	if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtextextended($1, 0))",
		"dispatchyard setup "+schema); err != nil {
		return false, fmt.Errorf("postgres: setup lock: %w", err)
	}
	q := pgx.Identifier{schema}.Sanitize()
	v, err := schemaVersion(ctx, tx, q)
	switch {
	case err != nil:
		return false, err
	case v > len(migrations):
		return false, fmt.Errorf("postgres: schema %s is at version %d, newer than this build's version %d; "+
			"run a newer dispatchyard", q, v, len(migrations))
	case v == len(migrations):
		return true, nil
	}
	m := migrations[v]
	sql := strings.NewReplacer("{{schema}}", q, "{{app}}", pgx.Identifier{appRole}.Sanitize()).Replace(m.SQL)
	if _, err := tx.Exec(ctx, sql); err != nil {
		return false, fmt.Errorf("postgres: migration %s on schema %s: %w", m.Name, q, err)
	}
	if _, err := tx.Exec(ctx, "INSERT INTO "+q+".schema_version (version) VALUES ($1)", m.Version); err != nil {
		return false, fmt.Errorf("postgres: record migration %s: %w", m.Name, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return false, fmt.Errorf("postgres: commit migration %s: %w", m.Name, err)
	}
	return false, nil
}

// schemaVersion returns the schema's version, 0 for a schema with no tables.
func schemaVersion(ctx context.Context, tx pgx.Tx, quotedSchema string) (int, error) {
	var exists bool
	if err := tx.QueryRow(ctx, "SELECT to_regclass($1) IS NOT NULL", quotedSchema+".schema_version").Scan(&exists); err != nil {
		return 0, fmt.Errorf("postgres: setup: %w", err)
	}
	if !exists {
		return 0, nil
	}
	var v int
	if err := tx.QueryRow(ctx, "SELECT coalesce(max(version), 0) FROM "+quotedSchema+".schema_version").Scan(&v); err != nil {
		return 0, fmt.Errorf("postgres: read schema version: %w", err)
	}
	return v, nil
}

func rollback(ctx context.Context, tx pgx.Tx) error {
	if err := tx.Rollback(context.WithoutCancel(ctx)); err != nil && !errors.Is(err, pgx.ErrTxClosed) {
		return fmt.Errorf("postgres: rollback: %w", err)
	}
	return nil
}
