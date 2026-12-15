package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/store/sqlite"
	"github.com/marcelomatao/dispatchyard/internal/verify"
)

const logVerifyUsage = `usage: dispatchyard ctl log verify --sqlite FILE (--customer ID | --all) [flags]

Check that a customer's event log is one unbroken hash chain, and name the
first event where it breaks. Exit status: 0 when every log checked is sound,
1 when one is broken or could not be read, 2 for a usage error.

Flags:
`

// logVerifyFlags holds the flags of ctl log verify.
type logVerifyFlags struct {
	sqlite   string
	customer string
	all      bool
}

func runLogVerify(args []string, stdout, stderr io.Writer) int {
	var fl logVerifyFlags
	fs := flag.NewFlagSet("dispatchyard ctl log verify", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		printf(stderr, "%s", logVerifyUsage)
		fs.PrintDefaults()
	}
	fs.StringVar(&fl.sqlite, "sqlite", "", "the local-mode log `file`")
	fs.StringVar(&fl.customer, "customer", "", "the customer `id` whose log to verify")
	fs.BoolVar(&fl.all, "all", false, "verify every customer in the log")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if err := fl.check(fs); err != nil {
		printf(stderr, "dispatchyard ctl log verify: %v\n\n", err)
		fs.Usage()
		return 2
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if err := fl.run(ctx, stdout); err != nil {
		printf(stderr, "dispatchyard ctl log verify: %v\n", err)
		return 1
	}
	return 0
}

// check returns the first usage error in the flags.
func (fl *logVerifyFlags) check(fs *flag.FlagSet) error {
	set := make(map[string]bool)
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
	switch {
	case fs.NArg() > 0:
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	case fl.sqlite == "":
		return errors.New("name the log file with --sqlite")
	case set["customer"] == fl.all:
		return errors.New("name one customer with --customer, or --all")
	case set["customer"] && fl.customer == "":
		return errors.New("--customer is empty")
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
	if len(customers) == 0 {
		printf(stdout, "no customer has events in the log\n")
		return nil
	}
	var broken bool
	for _, c := range customers {
		head, err := verify.Log(ctx, log, c, verify.Options{})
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

// open opens the store the flags name, and returns the customers to verify
// and a function that closes the store.
func (fl *logVerifyFlags) open(ctx context.Context) (eventlog.Store, []eventlog.CustomerID, func(), error) {
	customers := []eventlog.CustomerID{eventlog.CustomerID(fl.customer)}
	// sqlite.Open creates a missing file; a verify must not.
	if _, err := os.Stat(fl.sqlite); err != nil {
		return nil, nil, nil, fmt.Errorf("open the log: %w", err)
	}
	s, err := sqlite.Open(ctx, fl.sqlite)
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
