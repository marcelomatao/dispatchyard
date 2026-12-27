// Package modelaccount keeps the room of the broker's model accounts in
// each customer's log, as the model-account plugin gives it, so admission
// and the board read it.
package modelaccount

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	modelaccountv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/plugin/modelaccount/v1"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/resource"
)

const (
	// Every is how often Run reports.
	Every = time.Minute
	// listTimeout bounds one call to the plugin, which asks the providers.
	listTimeout = 30 * time.Second
	actor       = "plugin:model-accounts"
)

// Reporter records what the plugin says of its accounts.
type Reporter struct {
	plugin    modelaccountv1.ModelAccountClient
	resources *resource.Service
	log       *slog.Logger
}

// NewReporter returns a Reporter from plugin to resources. A nil log
// discards what goes wrong.
func NewReporter(plugin modelaccountv1.ModelAccountClient, resources *resource.Service, log *slog.Logger) *Reporter {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return &Reporter{plugin: plugin, resources: resources, log: log}
}

// Run reports the accounts of each of customers now and at every tick, until
// ctx ends. What fails is logged, and tried again at the next.
func (r *Reporter) Run(ctx context.Context, customers []eventlog.CustomerID, ticks <-chan time.Time) {
	for {
		if err := r.Report(ctx, customers); err != nil && ctx.Err() == nil {
			r.log.WarnContext(ctx, "model accounts: report their quotas", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticks:
		}
	}
}

// Report asks the plugin for its accounts and records, for each of
// customers, those that it may use and whose quotas changed: its own, and
// the ones of every customer's that none of its own has the name of. An
// account is recorded once its provider has said a quota, or that it has no
// limit; until then the log keeps what it last said. An account that it
// recorded before and may no longer use is recorded as gone.
func (r *Reporter) Report(ctx context.Context, customers []eventlog.CustomerID) error {
	call, cancel := context.WithTimeout(ctx, listTimeout)
	defer cancel()
	list, err := r.plugin.ListAccounts(call, &modelaccountv1.ListAccountsRequest{})
	if err != nil {
		return fmt.Errorf("modelaccount: list the accounts: %w", err)
	}
	var failed []error
	for _, c := range customers {
		var changed []resource.Account
		if err := r.resources.Read(ctx, c, func(v *resource.View) {
			changed = changes(v, accountsOf(list.GetAccounts(), c))
		}); err != nil {
			failed = append(failed, fmt.Errorf("modelaccount: read the accounts of %s: %w", c, err))
		}
		for _, a := range changed {
			if err := r.resources.ReportAccount(ctx, c, actor, a); err != nil {
				failed = append(failed, fmt.Errorf("modelaccount: record account %s of %s: %w", a.Name, c, err))
			}
		}
	}
	return errors.Join(failed...)
}

// listed is an account of the plugin's. Whether it is known says that its
// provider said its quotas, or that it has none.
type listed struct {
	resource.Account
	known bool
}

// accountsOf are the accounts of all that customer c may use.
func accountsOf(all []*modelaccountv1.Account, c eventlog.CustomerID) []listed {
	own := make(map[string]bool)
	for _, a := range all {
		if a.GetCustomer() == string(c) {
			own[a.GetName()] = true
		}
	}
	var out []listed
	for _, a := range all {
		if a.GetCustomer() != string(c) && (a.GetCustomer() != "" || own[a.GetName()]) {
			continue
		}
		acc := listed{Account: resource.Account{Name: a.GetName(), Provider: a.GetProvider(), BrokerOnly: !a.GetAgents()},
			known: a.GetNoLimit() || len(a.GetQuotas()) > 0}
		for _, q := range a.GetQuotas() {
			acc.Quotas = append(acc.Quotas, resource.Quota{
				Name: q.GetName(), Limit: q.GetLimit(), Used: q.GetUsed(), ResetsAt: q.GetResetsAt().AsTime()})
		}
		slices.SortFunc(acc.Quotas, func(x, y resource.Quota) int {
			if x.Name < y.Name {
				return -1
			}
			return 1
		})
		out = append(out, acc)
	}
	return out
}

// changes are the reports that bring v to accounts: of each that is known
// and is not as v has it, with the quotas v has of one that is not known but
// is for other calls now, and of each in v that this package reported and
// that is not in accounts, or has another provider there, as gone.
func changes(v *resource.View, accounts []listed) []resource.Account {
	var out []resource.Account
	there := make(map[string]bool)
	for _, a := range accounts {
		last, ok := v.Account(a.Name)
		there[a.Name] = a.known || last.Provider == a.Provider
		if ok && !a.known && there[a.Name] {
			a.Quotas, a.known = last.Quotas, true
		}
		if a.known && (!ok || !same(last.Account, a.Account)) {
			out = append(out, a.Account)
		}
	}
	for _, last := range v.Accounts() {
		if last.ReportedBy == actor && !there[last.Name] {
			out = append(out, resource.Account{Name: last.Name, Provider: last.Provider, Gone: true})
		}
	}
	return out
}

// same reports whether a and b, their quotas in order, say the same.
func same(a, b resource.Account) bool {
	return a.Provider == b.Provider && a.BrokerOnly == b.BrokerOnly && slices.EqualFunc(a.Quotas, b.Quotas, func(x, y resource.Quota) bool {
		return x.Name == y.Name && x.Limit == y.Limit && x.Used == y.Used && x.ResetsAt.Equal(y.ResetsAt)
	})
}
