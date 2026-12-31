package cli

import (
	"context"
	"flag"
	"io"
	"math"

	"google.golang.org/grpc"

	adminv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/admin/v1"
)

// decideFlags returns the flags of a command that decides about one version
// of a rule by calling do, and then prints done.
func decideFlags(done string, do func(adminv1.AdminServiceClient, context.Context, *adminv1.DecideRuleRequest, ...grpc.CallOption) (*adminv1.DecideRuleResponse, error)) func(*flag.FlagSet) callFunc {
	return func(fs *flag.FlagSet) callFunc {
		c := addConnFlags(fs, true)
		version := fs.Int("version", 0, "the `number` of the version you read, as rules list shows it (required)")
		return func(ctx context.Context, args []string, stdout io.Writer) error {
			if *version < 1 || *version > math.MaxInt32 {
				return usageErrorf("name the version you read with --version N, as rules list shows it")
			}
			conn, err := c.dial(ctx)
			if err != nil {
				return err
			}
			defer conn.close()
			req := &adminv1.DecideRuleRequest{RuleId: args[0], Version: int32(*version)}
			if req.CustomerId, err = c.customerFor(ctx, conn); err != nil {
				return err
			}
			resp, err := do(conn.client, ctx, req)
			if err != nil {
				return conn.describe(err)
			}
			if c.json {
				return writeJSON(stdout, resp)
			}
			printf(stdout, "%s version %d of rule %s.\n", done, *version, cleanLine(args[0]))
			return nil
		}
	}
}
