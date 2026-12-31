package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"

	"github.com/marcelomatao/dispatchyard/internal/config"
	"github.com/marcelomatao/dispatchyard/internal/replay"
)

const logReplayUsage = `usage: dispatchyard log replay (--sqlite FILE | --postgres-schema NAME) --customer ID [flags]

Run the learning loops over a customer's recorded log, as if they had run while
it was written, and compare what they would have chosen with the fixed values.
Read the report before you let the broker use what it learned. It changes
nothing in the log. A SQLite file is copied to the temporary folder first, and
the copy is removed at the end, so the broker may go on running.

For Postgres, the DSN comes from $` + dsnEnv + ` or from the file
--postgres-dsn-file names, never from a flag. Connect as the app role.

Flags:
`

// runLogReplay runs log replay.
func runLogReplay(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fl := logVerifyFlags{copied: true} // the same store, and one customer in it
	var policyFile string
	fs := flag.NewFlagSet("dispatchyard log replay", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		printf(stderr, logReplayUsage)
		fs.PrintDefaults()
	}
	fl.storeFlags(fs)
	fs.StringVar(&policyFile, "lease-policy", "", "the lease policy `file` to compare with, as the broker's lease_policy_file")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if err := fl.check(fs); err != nil {
		printf(stderr, "dispatchyard log replay: %v\n\n", err)
		fs.Usage()
		return 2
	}
	if err := replayLog(ctx, &fl, policyFile, stdout); err != nil {
		printf(stderr, "dispatchyard log replay: %v\n", err)
		return 1
	}
	return 0
}

func replayLog(ctx context.Context, fl *logVerifyFlags, policyFile string, stdout io.Writer) error {
	policy, err := config.LoadLeasePolicy(policyFile)
	if err != nil {
		return err
	}
	log, customers, closeLog, err := fl.open(ctx)
	if err != nil {
		return err
	}
	defer closeLog()
	r, err := replay.Run(ctx, log, customers[0], replay.Options{Policy: policy})
	if err != nil {
		return err
	}
	printReplay(stdout, r)
	return nil
}

// few marks a comparison of too few runs to say anything.
func few(n int) string {
	if n < replay.Enough {
		return fmt.Sprintf(" (weak: under %d)", replay.Enough)
	}
	return ""
}

func percent(share float64) string { return fmt.Sprintf("%.0f%%", 100*share) }

// printReplay writes r for a person to read.
func printReplay(w io.Writer, r replay.Report) {
	const day = "2006-01-02 15:04"
	printf(w, "customer %q: %d events from %s to %s UTC\n", r.Customer, r.Events, r.From.UTC().Format(day), r.To.UTC().Format(day))

	printf(w, "\nStep sizes (learned_sizes): memory held for each run, and the runs that needed more\n")
	for _, s := range r.Sizes {
		printf(w, "  %s, %d runs%s\n    fixed    %.1f GiB, %d needed more\n    learned  %.1f GiB, %d needed more\n", cleanLine(s.Kind), s.Runs, few(s.Runs),
			s.Fixed.GiB, s.Fixed.Over, s.Learned.GiB, s.Learned.Over)
		if s.Unknown > 0 {
			printf(w, "    %d more runs hit the cap they had, so what they needed is not known\n", s.Unknown)
		}
	}
	none(w, len(r.Sizes))

	printf(w, "\nMachines (learned_placement): the runs that went where each would have sent them, in times the usual\n")
	for _, p := range r.Places {
		printf(w, "  %s\n", cleanLine(p.Kind))
		for _, side := range []struct {
			name string
			replay.PlacesSide
		}{{"fixed  ", p.Fixed}, {"learned", p.Learned}} {
			took := "no time known"
			if side.Timed > 0 {
				took = fmt.Sprintf("%.2f times as long", side.Slowness)
			}
			printf(w, "    %s  %d runs%s, %s, %s failed\n", side.name, side.Runs, few(side.Runs), took, percent(side.Failed))
		}
	}
	none(w, len(r.Places))

	printf(w, "\nModels (models, learn): the calls that went to the model each would have chosen\n")
	for _, m := range r.Models {
		printf(w, "  %s\n", cleanLine(m.Class))
		for _, side := range []struct {
			name string
			replay.ModelsSide
		}{{"fixed  ", m.Fixed}, {"learned", m.Learned}} {
			printf(w, "    %s  %d calls%s, ", side.name, side.Calls, few(side.Calls))
			if side.Succeeded == 0 {
				printf(w, "no successes\n")
				continue
			}
			printf(w, "%s succeeded, a cost of %.2f for each success\n", percent(side.Succeeded), side.CostEach)
		}
	}
	none(w, len(r.Models))

	printf(w, "\nQuota (learned_quota): what was left at each reset, and how far off the forecasts of it were\n")
	for _, q := range r.Quotas {
		printf(w, "  %s, %s: %d resets with %s left; ", cleanLine(q.Account), cleanLine(q.Quota), q.Resets, percent(q.Left))
		if q.Forecasts == 0 {
			printf(w, "nothing was forecast\n")
			continue
		}
		printf(w, "%d forecasts%s, %s off\n", q.Forecasts, few(q.Forecasts), percent(q.Off))
	}
	none(w, len(r.Quotas))
	if r.Waits.Calls > 0 {
		printf(w, "  %d calls could wait, and %d of them would have been held back\n", r.Waits.Calls, r.Waits.Held)
	}

	printf(w, "\nChange sizes: whether the marked changes failed more, and whether a change's size tells the next step's memory\n")
	for _, c := range r.Changes {
		printf(w, "  %s, %s: %d changes%s, %d marked\n", cleanLine(c.Repo), cleanLine(c.Class), c.Claimed, few(c.Claimed), c.Marked)
		if c.Marked > 0 {
			printf(w, "    %s of the marked failed, and %s of the others\n", percent(c.MarkedFailed), percent(c.OthersFailed))
		}
		if c.Pairs > 0 {
			printf(w, "    size against memory: %.2f over %d steps%s; 1 goes together, 0 tells nothing\n", c.Memory, c.Pairs, few(c.Pairs))
		}
	}
	none(w, len(r.Changes))
}

func none(w io.Writer, n int) {
	if n == 0 {
		printf(w, "  nothing in the log to compare\n")
	}
}
