package httptransport

import (
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/resource"
)

const gib = 1 << 30

// The machines page shows each machine's room and each model account's
// quotas, as their latest reports give them, for one customer.
func TestMachinesPage(t *testing.T) {
	w := newWorld(t)
	ctx := t.Context()
	machine := resource.Machine{
		Name:   "builder-1",
		Memory: resource.Amount{Total: 64 * gib, Free: 40 * gib},
		Disk:   resource.Amount{Total: 1000 * gib, Free: 600 * gib},
		CPU:    resource.Amount{Total: 16000, Free: 9500},
		GPUs:   []resource.GPU{{Name: "gpu0", Memory: resource.Amount{Total: 24 * gib, Free: 20 * gib}}},
	}
	if err := w.resources.ReportMachine(ctx, "local", "node:builder-1", machine); err != nil {
		t.Fatal(err)
	}
	w.clock.Advance(time.Minute)
	machine.Memory.Free = 12 * gib
	if err := w.resources.ReportMachine(ctx, "local", "node:builder-1", machine); err != nil {
		t.Fatal(err)
	}
	if err := w.resources.ReportAccount(ctx, "local", "broker", resource.Account{
		Name: "anthropic-main", Provider: "anthropic",
		Quotas: []resource.Quota{{Name: "tokens per day", Limit: 5_000_000, Used: 1_250_000, ResetsAt: boardNow.Add(15 * time.Hour)}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := w.resources.ReportAccount(ctx, "local", "broker", resource.Account{Name: "router", Provider: "openrouter", BrokerOnly: true}); err != nil {
		t.Fatal(err)
	}
	if err := w.resources.ReportMachine(ctx, "acme", "node:acme-1", resource.Machine{
		Name: "acme-1", Memory: resource.Amount{Total: gib, Free: gib},
	}); err != nil {
		t.Fatal(err)
	}

	p := w.okPage(t, aViewerNow, "/board/machines?customer=local")
	row := p.byID("machine-builder-1")
	if row == nil {
		t.Fatalf("no row for builder-1:\n%s", p.text())
	}
	text := textOf(row)
	for _, want := range []string{"builder-1", "12.0 of 64.0 GiB", "600.0 of 1000.0 GiB", "9.5 of 16.0 cores",
		"gpu0 20.0 of 24.0 GiB", "2026-12-18 09:01 UTC", "node:builder-1"} {
		if !strings.Contains(text, want) {
			t.Errorf("builder-1's row does not show %q: %s", want, text)
		}
	}
	quota := p.byID("account-anthropic-main")
	if quota == nil {
		t.Fatalf("no row for the account:\n%s", p.text())
	}
	text = textOf(quota)
	for _, want := range []string{"anthropic-main", "anthropic", "agents", "tokens per day", "3750000 of 5000000", "2026-12-19 00:00 UTC"} {
		if !strings.Contains(text, want) {
			t.Errorf("the account's row does not show %q: %s", want, text)
		}
	}
	if row := p.byID("account-router"); row == nil || !strings.Contains(textOf(row), "no limit") || !strings.Contains(textOf(row), "the broker only") {
		t.Errorf("no row says that router has no limit and is for the broker only:\n%s", p.text())
	}
	if strings.Contains(p.text(), "acme-1") {
		t.Error("the page shows another customer's machine")
	}
	var nav []string
	for _, a := range p.all("a") {
		nav = append(nav, attr(a, "href"))
	}
	if !slices.Contains(nav, "/board/machines?customer=local") {
		t.Errorf("the navigation has no link to the machines page: %v", nav)
	}

	empty := w.okPage(t, aViewerNow, "/board/machines?customer=acme")
	if empty.byID("machine-acme-1") == nil || !strings.Contains(empty.text(), "No model account has reported yet.") {
		t.Errorf("acme's page:\n%s", empty.text())
	}
	if rec := serveWeb(t, aViewerNow, http.MethodGet, "/board/machines?customer=local", nil); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("a broker with no log = %d, want 503", rec.Code)
	}
	if rec := w.get(t, aViewerNow, "/board/machines?customer=nobody"); rec.Code != http.StatusNotFound {
		t.Errorf("an unknown customer = %d, want 404", rec.Code)
	}
}
