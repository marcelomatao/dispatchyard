package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/config"
	"github.com/marcelomatao/dispatchyard/internal/customer"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/move"
	"github.com/marcelomatao/dispatchyard/internal/observe"
	"github.com/marcelomatao/dispatchyard/internal/sealing"
	"github.com/marcelomatao/dispatchyard/internal/verify"
)

const logExportUsage = `usage: dispatchyard log export (--data-dir DIR | --config FILE) --out FILE --key-out FILE [flags]

Write a customer's log, with its hash chain, and the key its private fields are
sealed with, for another broker to take in with log import. Stop the broker
first: what it records meanwhile stays behind.

It makes two files, readable by you only. Send them by two ways: whoever has
both can read everything in the log. Delete the key file once the import is done.

Flags:
`

const logImportUsage = `usage: dispatchyard log import (--config FILE | --data-dir DIR) --customer ID --in FILE --key FILE

Take in a log that log export wrote, under the same customer id. The customer
must have no log here yet, so import it before anyone uses the id here. The whole
file is checked before anything changes, and it goes in whole or not at all.

Flags:
`

// moveFlags holds the flags of log export and log import.
type moveFlags struct {
	dataDir, config string
	customer        string
	file, key       string
	by, record      string // of log remove, as confirm and all are
	confirm         string
	all             bool
}

// moveCommand runs a command on one broker's log and keys, whose flags add
// adds to fs and check finds wrong or not.
func moveCommand(name, usage string, args []string, stderr io.Writer, add func(*flag.FlagSet, *moveFlags), check func(moveFlags) string, run func(moveFlags) error) int {
	var fl moveFlags
	fs := flag.NewFlagSet("dispatchyard "+name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		printf(stderr, "%s", usage)
		fs.PrintDefaults()
	}
	fs.StringVar(&fl.dataDir, "data-dir", "", "the local-mode broker's data `folder`")
	fs.StringVar(&fl.config, "config", "", "the cluster-mode broker's settings `file`; DISPATCHYARD_ variables count too")
	add(fs, &fl)
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	bad := ""
	switch {
	case fs.NArg() > 0:
		bad = fmt.Sprintf("unexpected argument %q", fs.Arg(0))
	case (fl.dataDir == "") == (fl.config == ""):
		bad = "name one broker: --data-dir or --config"
	default:
		bad = check(fl)
	}
	if bad != "" {
		printf(stderr, "dispatchyard %s: %s\n\n", name, bad)
		fs.Usage()
		return 2
	}
	if err := run(fl); err != nil {
		printf(stderr, "dispatchyard %s: %v\n", name, err)
		return 1
	}
	return 0
}

// twoFiles says what is wrong with the files of an export or an import.
func twoFiles(fl moveFlags) string {
	switch {
	case fl.file == "" || fl.key == "":
		return "name both files"
	case filepath.Clean(fl.file) == filepath.Clean(fl.key):
		return "the log and its key go in two files"
	}
	return ""
}

func runLogExport(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	return moveCommand("log export", logExportUsage, args, stderr, func(fs *flag.FlagSet, fl *moveFlags) {
		fs.StringVar(&fl.customer, "customer", "", "the customer `id` (default: the only one in the log)")
		fs.StringVar(&fl.file, "out", "", "the `file` to write the log to; it must not exist")
		fs.StringVar(&fl.key, "key-out", "", "the `file` to write the transfer key to; it must not exist")
	}, twoFiles, func(fl moveFlags) error { return fl.export(ctx, stdout, stderr) })
}

func runLogImport(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	return moveCommand("log import", logImportUsage, args, stderr, func(fs *flag.FlagSet, fl *moveFlags) {
		fs.StringVar(&fl.file, "in", "", "the `file` that log export wrote the log to")
		fs.StringVar(&fl.key, "key", "", "the `file` that log export wrote the transfer key to")
		fs.StringVar(&fl.customer, "customer", "", "the `id` of the customer whose log it is")
	}, func(fl moveFlags) string {
		if bad := twoFiles(fl); bad != "" || fl.customer != "" {
			return bad
		}
		return "name the customer whose log it is with --customer"
	}, func(fl moveFlags) error { return fl.take(ctx, stdout, stderr) })
}

// openOld opens a broker that is there already: opening a local broker's
// folder would make what is missing.
func (fl moveFlags) openOld(ctx context.Context, stderr io.Writer) (move.Broker, func(), error) {
	if fl.dataDir != "" {
		if _, err := os.Stat(filepath.Join(fl.dataDir, "events.db")); err != nil {
			return move.Broker{}, nil, fmt.Errorf("open the log: %w", err)
		}
	}
	return fl.open(ctx, stderr)
}

func (fl moveFlags) export(ctx context.Context, stdout, stderr io.Writer) error {
	from, closeBroker, err := fl.openOld(ctx, stderr)
	if err != nil {
		return err
	}
	defer closeBroker()
	c := eventlog.CustomerID(fl.customer)
	if c == "" {
		if c, err = onlyCustomer(ctx, from.Log); err != nil {
			return err
		}
	}
	check, err := fl.checkpoints()
	if err != nil {
		return err
	}
	out, err := os.OpenFile(fl.file, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("make the export: %w", err)
	}
	keep := false
	defer func() {
		_ = out.Close() // closed already, unless something failed
		if !keep {
			_ = os.Remove(fl.file) // this command made it
		}
	}()
	transfer, err := sealing.GenerateMasterKey(fl.key)
	if err != nil {
		return fmt.Errorf("make the transfer key: %w", err)
	}
	about, err := move.Export(ctx, from, c, transfer, out, time.Now(), check)
	if err == nil {
		err = errors.Join(out.Sync(), out.Close())
	}
	if err != nil {
		return errors.Join(err, os.Remove(fl.key))
	}
	keep = true
	printf(stdout, "Exported customer %q: %d events, the last one %s.\nThe log is in %s and its key in %s. Send them by two ways.\n",
		about.Customer, about.Events, about.Head, fl.file, fl.key)
	return nil
}

func (fl moveFlags) take(ctx context.Context, stdout, stderr io.Writer) error {
	transfer, err := sealing.LoadMasterKey(fl.key)
	if err != nil {
		return fmt.Errorf("open the transfer key: %w", err)
	}
	in, err := os.Open(fl.file)
	if err != nil {
		return fmt.Errorf("open the export: %w", err)
	}
	defer in.Close() //nolint:errcheck // read only
	to, closeBroker, err := fl.open(ctx, stderr)
	if err != nil {
		return err
	}
	defer closeBroker()
	about, err := move.Import(ctx, to, eventlog.CustomerID(fl.customer), transfer, in, time.Now())
	if err != nil {
		return err
	}
	head, err := verify.Log(ctx, to.Log, about.Customer, verify.Options{})
	if err != nil {
		return fmt.Errorf("check the log here: %w", err)
	}
	printf(stdout, "Imported customer %q: %d events, the last one %s. The log here is sound, with %d events.\nDelete %s now.\n",
		about.Customer, about.Events, about.Head, head.Seq, fl.key)
	return nil
}

// open opens the log and the keys of the broker the flags name.
func (fl moveFlags) open(ctx context.Context, stderr io.Writer) (move.Broker, func(), error) {
	if fl.dataDir != "" {
		log, err := openLocalLog(ctx, fl.dataDir)
		if err != nil {
			return move.Broker{}, nil, err
		}
		keys, err := openLocalKeys(fl.dataDir)
		if err != nil {
			return move.Broker{}, nil, errors.Join(err, log.Close())
		}
		return move.Broker{Log: log, Keys: keys}, func() { _ = log.Close() }, nil // every append has been synced
	}
	s, err := config.Load(fl.config, os.Environ())
	if err != nil {
		return move.Broker{}, nil, err
	}
	if s.Mode != config.ModeCluster {
		return move.Broker{}, nil, errors.New("--config is for a cluster's settings; name a local broker with --data-dir")
	}
	at, err := placePlugins(s)
	if err != nil {
		return move.Broker{}, nil, err
	}
	vault, err := openVault(ctx, s, at, observe.NewLogger(stderr, nil))
	if err != nil {
		return move.Broker{}, nil, err
	}
	keys, err := openClusterKeys(s)
	if err != nil {
		vault.close()
		return move.Broker{}, nil, fmt.Errorf("open the keys that seal blockers: %w", err)
	}
	sessions, _, closeSessions, err := openClusterSessions(ctx, s, vault)
	if err != nil {
		vault.close()
		return move.Broker{}, nil, err
	}
	return move.Broker{Log: sessions.Store, Keys: keys}, func() { closeSessions(); vault.close() }, nil
}

// checkpoints are what a local broker signed of its log, for the export to
// check it against.
func (fl moveFlags) checkpoints() (verify.Options, error) {
	pub := filepath.Join(fl.dataDir, localCheckpointKeyID+".pub")
	if fl.dataDir == "" {
		return verify.Options{}, nil
	}
	if _, err := os.Stat(pub); err != nil {
		return verify.Options{}, nil //nolint:nilerr // a broker that never signed any
	}
	check := logVerifyFlags{checkpoints: filepath.Join(fl.dataDir, "checkpoints"), keys: fileList{pub}}
	return check.options()
}

// onlyCustomer is the one customer with a log in store.
func onlyCustomer(ctx context.Context, store eventlog.Store) (eventlog.CustomerID, error) {
	lister, ok := store.(interface {
		Customers(context.Context) ([]eventlog.CustomerID, error)
	})
	if !ok {
		return "", errors.New("name the customer with --customer")
	}
	all, err := lister.Customers(ctx)
	if err != nil {
		return "", err
	}
	all = slices.DeleteFunc(all, func(c eventlog.CustomerID) bool { return c == customer.Registry })
	switch len(all) {
	case 0:
		return "", errors.New("the log is empty")
	case 1:
		return all[0], nil
	}
	names := make([]string, len(all))
	for i, c := range all {
		names[i] = string(c)
	}
	return "", fmt.Errorf("the log has customers %s: name one with --customer", strings.Join(names, ", "))
}
