package cli

import (
	"context"
	"flag"
	"io"
	"strconv"

	adminv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/admin/v1"
)

// agentCalls are the commands of `dispatchyard agents`.
var agentCalls = []call{
	{name: "agents list", summary: "list a customer's agents and their live and stale sessions", flags: agentsListFlags},
}

func agentsListFlags(fs *flag.FlagSet) callFunc {
	c := addConnFlags(fs, true)
	return func(ctx context.Context, _ []string, stdout io.Writer) error {
		conn, err := c.dial(ctx)
		if err != nil {
			return err
		}
		defer conn.close()
		customer, err := c.customerFor(ctx, conn)
		if err != nil {
			return err
		}
		all := new(adminv1.ListAgentsResponse)
		err = allPages(func(token string) (string, error) {
			resp, err := conn.client.ListAgents(ctx, &adminv1.ListAgentsRequest{CustomerId: customer, PageToken: token})
			if err != nil {
				return "", conn.describe(err)
			}
			all.Agents = append(all.Agents, resp.GetAgents()...)
			return resp.GetNextPageToken(), nil
		})
		if err != nil {
			return err
		}
		if c.json {
			return writeJSON(stdout, all)
		}
		tab := newTable(stdout, "NAME", "OWNER", "LIVE", "STALE")
		for _, a := range all.GetAgents() {
			tab.row(a.GetName(), a.GetOwner(),
				strconv.Itoa(int(a.GetLiveSessions())), strconv.Itoa(int(a.GetStaleSessions())))
		}
		return tab.flush()
	}
}
