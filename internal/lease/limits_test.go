package lease

import (
	"strings"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
)

// A customer's own limits take the place of the policy's, one by one, on
// its log and on no other's.
func TestACustomersOwnLimits(t *testing.T) {
	p := DefaultPolicy()
	p.PerAgent, p.PerCustomer, p.QueuedPerAgent, p.QueuedPerCustomer = 1, 1, 1, 1
	p.Customers = map[eventlog.CustomerID]Limits{acme: {PerAgent: 2, PerCustomer: 2, QueuedPerCustomer: 5}, "globex": {PerCustomer: 9}}
	if err := p.Check(); err != nil {
		t.Fatal(err)
	}
	for c, want := range map[eventlog.CustomerID]Limits{
		"": {1, 1, 1, 1}, "initech": {1, 1, 1, 1}, acme: {2, 2, 1, 5}, "globex": {1, 9, 1, 1},
	} {
		if got := p.limits(c); got != want {
			t.Errorf("the limits of %q = %+v, want %+v", c, got, want)
		}
	}
	v := newView(p)
	applyAll(t, v, []eventlog.Event{machineReport(t, "builder-1", 900*gib, 1000*gib, 900*gib, 1000*gib, t0)})
	applyAll(t, v, path("l1", Granted))
	if got := v.admit(leaseOf("new", "build-bot", "test", Amounts{}), time.Time{}); got.machine != "builder-1" {
		t.Errorf("acme's second lease: %+v, want it granted", got)
	}
	applyAll(t, v, path("l2", Running))
	if got := v.admit(leaseOf("new", "docs-bot", "test", Amounts{}), time.Time{}); !strings.Contains(got.reason, "customer holds 2 leases") {
		t.Errorf("acme's third lease: %+v, want it to wait on acme's limit", got)
	}
	v.leases["q"] = &Lease{ID: "q", Agent: "build-bot", State: Queued}
	if err := v.roomToQueue("build-bot", Step{Kind: "test"}); err == nil {
		t.Error("a second queued lease of build-bot: want the policy's limit, which acme keeps")
	}
	if err := v.roomToQueue("docs-bot", Step{Kind: "test"}); err != nil {
		t.Errorf("docs-bot's first queued lease: %v", err)
	}

	p.Customers["globex"] = Limits{PerAgent: 3}
	if err := p.Check(); err == nil || !strings.Contains(err.Error(), "globex") {
		t.Errorf("3 leases per agent and 1 per customer for globex: %v, want an error that names it", err)
	}
}
