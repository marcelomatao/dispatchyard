package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/jackc/pgx/v5"

	"github.com/marcelomatao/dispatchyard/internal/config"
	"github.com/marcelomatao/dispatchyard/internal/store/postgres"
)

const migrateUsage = `usage: dispatchyard migrate --postgres-schema NAME --app-role NAME [--postgres-dsn-file FILE]

Bring the cluster's Postgres schema to the version this build reads and
writes, and grant the app role what the broker needs: to read and append to
the log, nothing more. Run it before the first start and after an upgrade,
as the role that owns the tables, never as the app role: the broker connects
as the app role, which row-level security binds only while it owns nothing.
The schema must exist and belong to the owner role. Running it again on an
up-to-date schema changes nothing.

The owner's DSN comes from $` + dsnEnv + ` or from the file
--postgres-dsn-file names, readable by its owner only, never from a flag.

Flags:
`

// migrateFlags adds the migrate command's flags to fs.
func migrateFlags(fs *flag.FlagSet) runFunc {
	fs.Usage = func() {
		printf(fs.Output(), "%s", migrateUsage)
		fs.PrintDefaults()
	}
	schema := fs.String("postgres-schema", "", "the `schema` the log's tables are in, as postgres_schema names it")
	app := fs.String("app-role", "", "the `role` the broker connects as, which postgres_dsn names")
	dsnFile := fs.String("postgres-dsn-file", "", "a `file` holding the owner role's DSN, readable by its owner only")
	return func(ctx context.Context, _ string, stdout, stderr io.Writer) int {
		if err := checkMigrate(fs, *schema, *app, *dsnFile); err != nil {
			printf(stderr, "dispatchyard migrate: %v\n\n", err)
			fs.Usage()
			return 2
		}
		if err := runMigrate(ctx, *schema, *app, *dsnFile); err != nil {
			printf(stderr, "dispatchyard migrate: %v\n", err)
			return 1
		}
		printf(stdout, "schema %s is at version %d\n", *schema, postgres.Version)
		return 0
	}
}

// checkMigrate returns the first usage error in migrate's flags.
func checkMigrate(fs *flag.FlagSet, schema, app, dsnFile string) error {
	switch {
	case fs.NArg() > 0:
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	case schema == "":
		return errors.New("name the schema with --postgres-schema")
	case app == "":
		return errors.New("name the app role with --app-role")
	case dsnFile == "" && os.Getenv(dsnEnv) == "":
		return fmt.Errorf("set $%s or --postgres-dsn-file to the owner role's DSN", dsnEnv)
	}
	if err := config.CheckPostgresSchema(schema); err != nil {
		return fmt.Errorf("--postgres-schema %w", err)
	}
	return nil
}

// runMigrate connects with the owner's DSN, from dsnFile or else the
// environment, and sets the schema up for the app role.
func runMigrate(ctx context.Context, schema, app, dsnFile string) error {
	dsn := os.Getenv(dsnEnv)
	if dsnFile != "" {
		var err error
		if dsn, err = readDSNFile(dsnFile); err != nil {
			return err
		}
	}
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		// pgx's parse errors may quote the DSN, password and all.
		return errors.New("the owner's DSN is not a Postgres connection string")
	}
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		return fmt.Errorf("connect to Postgres: %w", err)
	}
	defer conn.Close(context.WithoutCancel(ctx)) //nolint:errcheck // each migration committed or rolled back already
	var user string
	if err := conn.QueryRow(ctx, "SELECT current_user").Scan(&user); err != nil {
		return fmt.Errorf("read the connected role: %w", err)
	}
	if user == app {
		return fmt.Errorf("connected as the app role %q: run migrate as the role that owns the tables, "+
			"since the app role is bound by row-level security only while it owns none", app)
	}
	return postgres.Setup(ctx, conn, schema, app)
}
