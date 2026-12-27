package cli

import (
	"context"
	"flag"
	"fmt"
	"io"
	"strings"

	"github.com/marcelomatao/dispatchyard/internal/erase"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/verify"
)

const logRemoveUsage = `usage: dispatchyard log remove (--config FILE | --data-dir DIR) --customer ID (--record ID | --everything) --by NAME

Make the text of one record, or every text of a customer, unreadable for good.
A record is a blocker with its answers (blk_...), a rule with its versions
(rul_...) or one version of the notes for the judgment agent (notes-N).

The log keeps its events and its hash chain. The key that opens the text is
destroyed, and the log says who removed what. Nobody can undo it. Backups of the
keys made before still open the text, so delete them too.

Flags:
`

func runLogRemove(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	return moveCommand("log remove", logRemoveUsage, args, stderr, func(fs *flag.FlagSet, fl *moveFlags) {
		fs.StringVar(&fl.customer, "customer", "", "the customer `id` whose text to remove")
		fs.StringVar(&fl.record, "record", "", "the record's `id`, as the board and dispatchyard blockers list it")
		fs.BoolVar(&fl.all, "everything", false, "remove every text of the customer, who can have no new one")
		fs.StringVar(&fl.by, "by", "", "the `name` of who removes it, for the log")
	}, func(fl moveFlags) string {
		switch {
		case fl.customer == "":
			return "name the customer with --customer"
		case (fl.record == "") != fl.all:
			return "name one record with --record, or --everything"
		case fl.by == "":
			return "say who removes it with --by"
		}
		return ""
	}, func(fl moveFlags) error { return fl.remove(ctx, stdout, stderr) })
}

func (fl moveFlags) remove(ctx context.Context, stdout, stderr io.Writer) error {
	at, closeBroker, err := fl.openOld(ctx, stderr)
	if err != nil {
		return err
	}
	defer closeBroker()
	s, c := erase.NewService(at.Log, at.Keys, nil), eventlog.CustomerID(fl.customer)
	what := "every text"
	if fl.all {
		err = s.Customer(ctx, fl.by, c)
	} else {
		what, err = "the text of "+fl.record, s.Record(ctx, fl.by, c, fl.record)
	}
	if err != nil {
		return err
	}
	head, err := verify.Log(ctx, at.Log, c, verify.Options{})
	if err != nil {
		return fmt.Errorf("check the log: %w", err)
	}
	printf(stdout, "Removed %s of customer %q. The log is sound, with %d events.\nDelete the backups of the keys made before now: they still open it.\n", what, c, head.Seq)
	if fl.all {
		return nil
	}
	copies, err := s.Copies(ctx, c, fl.record)
	if err != nil {
		return err
	}
	if len(copies) > 0 {
		printf(stdout, "These records may repeat what it says, and still open. Remove those that do:\n  %s\n", strings.Join(copies, "\n  "))
	}
	return nil
}
