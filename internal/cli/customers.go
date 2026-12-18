package cli

import (
	"context"
	"flag"
	"io"

	adminv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/admin/v1"
)

// customerCalls are the commands of `dispatchyard customers`, which only
// admins may call.
var customerCalls = []call{
	{
		name: "customers create", summary: "create a customer, with its own key and its own log (admins only)",
		args: []string{"NAME"}, flags: customersCreateFlags,
	},
	{name: "customers list", summary: "list the customers (admins only)", flags: customersListFlags},
}

func customersCreateFlags(fs *flag.FlagSet) callFunc {
	c := addConnFlags(fs, false)
	return func(ctx context.Context, args []string, stdout io.Writer) error {
		conn, err := c.dial(ctx)
		if err != nil {
			return err
		}
		defer conn.close()
		created, err := conn.client.CreateCustomer(ctx, &adminv1.CreateCustomerRequest{CustomerId: args[0]})
		if err != nil {
			return conn.describe(err)
		}
		if c.json {
			return writeJSON(stdout, created)
		}
		printf(stdout, "Created customer %s.\n", cleanLine(created.GetId()))
		return nil
	}
}

func customersListFlags(fs *flag.FlagSet) callFunc {
	c := addConnFlags(fs, false)
	return func(ctx context.Context, _ []string, stdout io.Writer) error {
		conn, err := c.dial(ctx)
		if err != nil {
			return err
		}
		defer conn.close()
		all := new(adminv1.ListCustomersResponse)
		err = allPages(func(token string) (string, error) {
			resp, err := conn.client.ListCustomers(ctx, &adminv1.ListCustomersRequest{PageToken: token})
			if err != nil {
				return "", conn.describe(err)
			}
			all.Customers = append(all.Customers, resp.GetCustomers()...)
			return resp.GetNextPageToken(), nil
		})
		if err != nil {
			return err
		}
		if c.json {
			return writeJSON(stdout, all)
		}
		tab := newTable(stdout, "ID", "SOURCE", "CREATED", "BY")
		for _, cu := range all.GetCustomers() {
			source, by := "created", cu.GetCreatedBy()
			if cu.GetConfigured() {
				source = "settings"
			}
			if by == "" {
				by = "-"
			}
			tab.row(cu.GetId(), source, timeText(cu.GetCreateTime()), by)
		}
		return tab.flush()
	}
}
