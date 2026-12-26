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
// account is recorded once its provider has said a quota.
func (r *Reporter) Report(ctx context.Context, customers []eventlog.CustomerID) error {
	call, cancel := context.WithTimeout(ctx, listTimeout)
	defer cancel()
	list, err := r.plugin.ListAccounts(call, &modelaccountv1.ListAccountsRequest{})
	if err != nil {
		return fmt.Errorf("modelaccount: list the accounts: %w", err)
	}
	var failed []error
	for _, c := range customers {
		for _, a := range accountsOf(list.GetAccounts(), c) {
			if len(a.Quotas) == 0 {
				continue
			}
			if err := r.record(ctx, c, a); err != nil {
				failed = append(failed, fmt.Errorf("modelaccount: record account %s of %s: %w", a.Name, c, err))
			}
		}
	}
	return errors.Join(failed...)
}

// accountsOf are the accounts of all that customer c may use.
func accountsOf(all []*modelaccountv1.Account, c eventlog.CustomerID) []resource.Account {
	own := make(map[string]bool)
	for _, a := range all {
		if a.GetCustomer() == string(c) {
			own[a.GetName()] = true
		}
	}
	var out []resource.Account
	for _, a := range all {
		if a.GetCustomer() != string(c) && (a.GetCustomer() != "" || own[a.GetName()]) {
			continue
		}
		acc := resource.Account{Name: a.GetName(), Provider: a.GetProvider()}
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

// record records a in c's log, unless the last report says the same.
func (r *Reporter) record(ctx context.Context, c eventlog.CustomerID, a resource.Account) error {
	same := false
	err := r.resources.Read(ctx, c, func(v *resource.View) {
		last, ok := v.Account(a.Name)
		same = ok && last.Provider == a.Provider && slices.EqualFunc(last.Quotas, a.Quotas, func(x, y resource.Quota) bool {
			return x.Name == y.Name && x.Limit == y.Limit && x.Used == y.Used && x.ResetsAt.Equal(y.ResetsAt)
		})
	})
	if err != nil || same {
		return err
	}
	return r.resources.ReportAccount(ctx, c, actor, a)
}
