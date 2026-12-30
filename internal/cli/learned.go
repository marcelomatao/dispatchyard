package cli

import (
	"context"
	"flag"
	"io"
	"math"
	"strconv"
	"strings"

	adminv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/admin/v1"
)

// learnedCalls are the commands of `dispatchyard learned`.
var learnedCalls = []call{
	{name: "learned list", summary: "list what the broker learned from a customer's log", flags: learnedListFlags},
	{name: "learned rollback", summary: "put the version before the one in force back, or none (admins only)", flags: learnedRollbackFlags},
}

func learnedListFlags(fs *flag.FlagSet) callFunc {
	c := addConnFlags(fs, true)
	return func(ctx context.Context, _ []string, stdout io.Writer) error {
		conn, err := c.dial(ctx)
		if err != nil {
			return err
		}
		defer conn.close()
		req := new(adminv1.ListLearnedValuesRequest)
		if req.CustomerId, err = c.customerFor(ctx, conn); err != nil {
			return err
		}
		all := new(adminv1.ListLearnedValuesResponse)
		err = allPages(func(token string) (string, error) {
			req.PageToken = token
			resp, err := conn.client.ListLearnedValues(ctx, req)
			if err != nil {
				return "", conn.describe(err)
			}
			all.Values = append(all.Values, resp.GetValues()...)
			return resp.GetNextPageToken(), nil
		})
		if err != nil {
			return err
		}
		if c.json {
			return writeJSON(stdout, all)
		}
		tab := newTable(stdout, "LOOP", "OF", "VERSION", "USED", "RUNS", "VALUE", "WHY")
		for _, v := range all.GetValues() {
			used, version, runs, value, why := "no", "-", "-", "none: rolled back by "+v.GetRolledBackBy(), "-"
			if v.GetUsed() {
				used = "yes"
			}
			if now := v.GetNow(); now != nil {
				version, runs, value, why = strconv.Itoa(int(now.GetVersion())), strconv.Itoa(int(now.GetRuns())), now.GetValue(), now.GetWhy()
			}
			tab.row(v.GetLoop(), strings.Join(v.GetOf(), ", "), version, used, runs, value, why)
		}
		return tab.flush()
	}
}

func learnedRollbackFlags(fs *flag.FlagSet) callFunc {
	c := addConnFlags(fs, true)
	req := new(adminv1.RollBackLearnedValueRequest)
	fs.StringVar(&req.Loop, "loop", "", "the `loop` that learned the value, as learned list shows it (required)")
	fs.Func("of", "what the value is about, as learned list shows it: once for each of its `words`", func(s string) error {
		req.Of = append(req.Of, s)
		return nil
	})
	version := fs.Int("version", 0, "the `number` of the version in force, as learned list shows it (required)")
	return func(ctx context.Context, _ []string, stdout io.Writer) error {
		if req.GetLoop() == "" || *version < 1 || *version > math.MaxInt32 {
			return usageErrorf("name the value with --loop, --of and --version, as learned list shows it")
		}
		conn, err := c.dial(ctx)
		if err != nil {
			return err
		}
		defer conn.close()
		req.Version = int32(*version)
		if req.CustomerId, err = c.customerFor(ctx, conn); err != nil {
			return err
		}
		resp, err := conn.client.RollBackLearnedValue(ctx, req)
		if err != nil {
			return conn.describe(err)
		}
		if c.json {
			return writeJSON(stdout, resp)
		}
		printf(stdout, "Rolled back version %d.\n", *version)
		return nil
	}
}
