package httptransport

import (
	"context"
	"fmt"
	"net/http"
	"net/url"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/resource"
)

// machineRow is one machine's room as the page shows it.
type machineRow struct {
	Name, Memory, Disk, CPU string
	GPUs                    []string
	Reported                *stamp
	ReportedBy              string
}

// quotaRow is one quota of a model account as the page shows it.
type quotaRow struct {
	Name, Room string
	Resets     *stamp
}

// accountRow is one model account as the page shows it.
type accountRow struct {
	Name, Provider string
	For            string // whose calls it is for
	Quotas         []quotaRow
	Reported       *stamp
	ReportedBy     string
}

// machinesPage is a customer's machines and model accounts.
type machinesPage struct {
	Machines []machineRow
	Accounts []accountRow
}

// machines shows customer c's machines and model accounts, each with the
// room its latest report gives, kept up to date by the live route.
func (b *board) machines(w http.ResponseWriter, r *http.Request) {
	c, ok := b.customerOf(w, r)
	if !ok {
		return
	}
	if b.Resources == nil {
		b.fail(w, r, http.StatusServiceUnavailable, "Not available: this broker keeps no machines.")
		return
	}
	live, err := b.liveURL(r.Context(), c, url.Values{"view": {liveMachines}})
	if err != nil {
		b.internal(w, r, "machines not followed", err)
		return
	}
	out, err := b.listMachines(r.Context(), c)
	if err != nil {
		b.internal(w, r, "machines not read", err)
		return
	}
	b.render(w, r, http.StatusOK, "machines", view{Title: "Machines", Customer: c, Page: out, Live: live})
}

// listMachines returns customer c's machines and model accounts as the
// page shows them.
func (b *board) listMachines(ctx context.Context, c eventlog.CustomerID) (machinesPage, error) {
	var out machinesPage
	err := b.Resources.Read(ctx, c, func(v *resource.View) {
		for _, m := range v.Machines() {
			row := machineRow{
				Name: m.Name, Memory: gibOf(m.Memory), Disk: gibOf(m.Disk),
				CPU:      fmt.Sprintf("%.1f of %.1f cores", float64(m.CPU.Free)/1000, float64(m.CPU.Total)/1000),
				Reported: stampOf(m.ReportedAt), ReportedBy: m.ReportedBy,
			}
			for _, g := range m.GPUs {
				row.GPUs = append(row.GPUs, g.Name+" "+gibOf(g.Memory))
			}
			out.Machines = append(out.Machines, row)
		}
		for _, a := range v.Accounts() {
			row := accountRow{Name: a.Name, Provider: a.Provider, For: "agents", Reported: stampOf(a.ReportedAt), ReportedBy: a.ReportedBy}
			if a.BrokerOnly {
				row.For = "the broker only"
			}
			for _, q := range a.Quotas {
				row.Quotas = append(row.Quotas, quotaRow{
					Name: q.Name, Room: fmt.Sprintf("%d of %d", q.Room(), q.Limit), Resets: stampOf(q.ResetsAt),
				})
			}
			out.Accounts = append(out.Accounts, row)
		}
	})
	return out, err
}

// gibOf is an amount of bytes free of its total, in GiB.
func gibOf(a resource.Amount) string {
	return fmt.Sprintf("%.1f of %.1f GiB", float64(a.Free)/(1<<30), float64(a.Total)/(1<<30))
}
