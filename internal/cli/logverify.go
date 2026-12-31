package cli

import (
	"context"
	"crypto/ed25519"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/marcelomatao/dispatchyard/internal/checkpoint"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/store/postgres"
	"github.com/marcelomatao/dispatchyard/internal/store/sqlite"
	"github.com/marcelomatao/dispatchyard/internal/verify"
)

// dsnEnv names the environment variable that holds the Postgres DSN. A DSN
// carries a password, so it never comes from a flag, which any user on the
// machine can read in the process list.
const dsnEnv = "DISPATCHYARD_POSTGRES_DSN"

// maxDSNFileSize bounds what is read from a DSN file.
const maxDSNFileSize = 4 << 10

const logVerifyUsage = `usage: dispatchyard %s (--sqlite FILE | --postgres-schema NAME) (--customer ID | --all) [flags]

Check that a customer's event log is one unbroken hash chain, and name the
first event where it breaks. Exit status: 0 when every log checked is sound,
1 when one is broken or could not be read, 2 for a usage error.

For Postgres, the DSN comes from $` + dsnEnv + ` or from the file
--postgres-dsn-file names, never from a flag. Connect as the app role.
--all needs --sqlite: the Postgres app role cannot see every customer.

With --checkpoints, the log is also checked against its signed checkpoints,
which catches a changed and resealed last event and events dropped from the
end; each --checkpoint-key names a trusted public key file, ID.pub.

Flags:
`

// logVerifyFlags holds the flags of ctl log verify.
type logVerifyFlags struct {
	sqlite, pgSchema, pgDSNFile string
	customer                    string
	all                         bool
	checkpoints                 string
	keys                        fileList
	// copied reads a SQLite log from a copy, so that its files stay as they
	// are.
	copied bool
}

// fileList is a flag that may be given more than once.
type fileList []string

func (l *fileList) String() string { return strings.Join(*l, ",") }

func (l *fileList) Set(v string) error {
	*l = append(*l, v)
	return nil
}

// runLogVerify runs log verify, called by name: "log verify", or "ctl log
// verify" as it was first called.
func runLogVerify(ctx context.Context, name string, args []string, stdout, stderr io.Writer) int {
	var fl logVerifyFlags
	fs := flag.NewFlagSet("dispatchyard "+name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		printf(stderr, logVerifyUsage, name)
		fs.PrintDefaults()
	}
	fl.storeFlags(fs)
	fs.BoolVar(&fl.all, "all", false, "verify every customer in the log")
	fs.StringVar(&fl.checkpoints, "checkpoints", "", "the checkpoint `folder`")
	fs.Var(&fl.keys, "checkpoint-key", "a trusted checkpoint public key `file` ID.pub; may be repeated")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if err := fl.check(fs); err != nil {
		printf(stderr, "dispatchyard %s: %v\n\n", name, err)
		fs.Usage()
		return 2
	}
	if err := fl.run(ctx, stdout); err != nil {
		printf(stderr, "dispatchyard %s: %v\n", name, err)
		return 1
	}
	return 0
}

// storeFlags adds the flags that name a customer's log.
func (fl *logVerifyFlags) storeFlags(fs *flag.FlagSet) {
	fs.StringVar(&fl.sqlite, "sqlite", "", "the local-mode log `file`")
	fs.StringVar(&fl.pgSchema, "postgres-schema", "", "the cluster-mode Postgres `schema`")
	fs.StringVar(&fl.pgDSNFile, "postgres-dsn-file", "", "a `file` holding the Postgres DSN, readable by its owner only")
	fs.StringVar(&fl.customer, "customer", "", "the customer `id` whose log to read")
}

// check returns the first usage error in the flags.
func (fl *logVerifyFlags) check(fs *flag.FlagSet) error {
	set := make(map[string]bool)
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
	switch {
	case fs.NArg() > 0:
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	case set["sqlite"] == set["postgres-schema"]:
		return errors.New("name one store: --sqlite or --postgres-schema")
	case fl.sqlite == "" && fl.pgSchema == "":
		return errors.New("the store's name is empty")
	case set["customer"] == fl.all:
		return errors.New("name one customer with --customer, or --all")
	case set["customer"] && fl.customer == "":
		return errors.New("--customer is empty")
	case set["sqlite"] && set["postgres-dsn-file"]:
		return errors.New("--postgres-dsn-file goes with --postgres-schema")
	case set["postgres-schema"] && fl.all:
		return errors.New("--all needs --sqlite; name the customer with --customer")
	case set["postgres-schema"] && fl.pgDSNFile == "" && os.Getenv(dsnEnv) == "":
		return fmt.Errorf("set $%s or --postgres-dsn-file", dsnEnv)
	case (fl.checkpoints == "") != (len(fl.keys) == 0):
		return errors.New("--checkpoints and --checkpoint-key go together")
	}
	for _, k := range fl.keys {
		if filepath.Ext(k) != ".pub" {
			return fmt.Errorf("--checkpoint-key %s does not end in .pub", k)
		}
	}
	return nil
}

// errBroken is returned by run when a log is broken; the break is printed.
var errBroken = errors.New("a log is broken")

// run verifies each customer's log, printing one line for each, and returns
// errBroken when any is broken.
func (fl *logVerifyFlags) run(ctx context.Context, stdout io.Writer) error {
	log, customers, closeLog, err := fl.open(ctx)
	if err != nil {
		return err
	}
	defer closeLog()
	opts, err := fl.options()
	if err != nil {
		return err
	}
	if len(customers) == 0 {
		printf(stdout, "no customer has events in the log\n")
		return nil
	}
	var broken bool
	for _, c := range customers {
		head, err := verify.Log(ctx, log, c, opts)
		var b *verify.Break
		switch {
		case errors.As(err, &b):
			printf(stdout, "customer %q: broken at seq %d: %s\n", c, b.Seq, b.Reason)
			broken = true
		case err != nil:
			return err
		default:
			printf(stdout, "customer %q: sound, %d events\n", c, head.Seq)
		}
	}
	if broken {
		return errBroken
	}
	return nil
}

// options returns the verify options for the checkpoint flags.
func (fl *logVerifyFlags) options() (verify.Options, error) {
	if fl.checkpoints == "" {
		return verify.Options{}, nil
	}
	// NewFolderStore creates a missing folder; a verify must not.
	info, err := os.Stat(fl.checkpoints)
	switch {
	case err != nil:
		return verify.Options{}, fmt.Errorf("checkpoint folder: %w", err)
	case !info.IsDir():
		return verify.Options{}, fmt.Errorf("checkpoint folder %s is not a folder", fl.checkpoints)
	}
	store, err := checkpoint.NewFolderStore(fl.checkpoints)
	if err != nil {
		return verify.Options{}, err
	}
	keys := make(map[string]ed25519.PublicKey, len(fl.keys))
	for _, k := range fl.keys {
		id := strings.TrimSuffix(filepath.Base(k), ".pub")
		if keys[id], err = checkpoint.LoadPublicKey(filepath.Dir(k), id); err != nil {
			return verify.Options{}, err
		}
	}
	v, err := checkpoint.NewVerifier(keys)
	if err != nil {
		return verify.Options{}, err
	}
	return verify.Options{Checkpoints: store, Verifier: v}, nil
}

// open opens the store the flags name, and returns the customers to verify
// and a function that closes the store.
func (fl *logVerifyFlags) open(ctx context.Context) (eventlog.Store, []eventlog.CustomerID, func(), error) {
	customers := []eventlog.CustomerID{eventlog.CustomerID(fl.customer)}
	if fl.pgSchema != "" {
		s, closeStore, err := openPostgres(ctx, fl.pgSchema, fl.pgDSNFile)
		return s, customers, closeStore, err
	}
	// sqlite.Open creates a missing file; a verify must not.
	if _, err := os.Stat(fl.sqlite); err != nil {
		return nil, nil, nil, fmt.Errorf("open the log: %w", err)
	}
	open := sqlite.Open
	if fl.copied {
		open = sqlite.OpenCopy
	}
	s, err := open(ctx, fl.sqlite)
	if err != nil {
		return nil, nil, nil, err
	}
	closeStore := func() { _ = s.Close() } // read only: nothing to lose on close
	if fl.all {
		if customers, err = s.Customers(ctx); err != nil {
			closeStore()
			return nil, nil, nil, err
		}
	}
	return s, customers, closeStore, nil
}

// openPostgres connects to the store in schema, with the DSN read from
// dsnFile or, when that is empty, from the environment.
func openPostgres(ctx context.Context, schema, dsnFile string) (eventlog.Store, func(), error) {
	dsn := os.Getenv(dsnEnv)
	if dsnFile != "" {
		var err error
		if dsn, err = readDSNFile(dsnFile); err != nil {
			return nil, nil, err
		}
	}
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		return nil, nil, fmt.Errorf("postgres: %w", err)
	}
	s, err := postgres.New(ctx, pool, schema)
	if err != nil {
		pool.Close()
		return nil, nil, err
	}
	return s, func() { s.Close(); pool.Close() }, nil
}

// readDSNFile reads a DSN from path, refusing a file that group or others may
// use, since it holds a password.
func readDSNFile(path string) (string, error) {
	f, err := os.Open(path) //nolint:gosec // the operator names the file
	if err != nil {
		return "", fmt.Errorf("read the DSN file: %w", err)
	}
	defer f.Close() //nolint:errcheck // read only
	info, err := f.Stat()
	switch {
	case err != nil:
		return "", fmt.Errorf("read the DSN file: %w", err)
	case !info.Mode().IsRegular():
		return "", fmt.Errorf("the DSN file %s is not a regular file", path)
	case info.Mode().Perm()&0o077 != 0:
		return "", fmt.Errorf("the DSN file %s has mode %#o; run chmod 600 on it", path, info.Mode().Perm())
	}
	b, err := io.ReadAll(io.LimitReader(f, maxDSNFileSize+1))
	if err != nil {
		return "", fmt.Errorf("read the DSN file: %w", err)
	}
	if len(b) > maxDSNFileSize {
		return "", fmt.Errorf("the DSN file %s is over %d bytes", path, maxDSNFileSize)
	}
	return strings.TrimSpace(string(b)), nil
}
