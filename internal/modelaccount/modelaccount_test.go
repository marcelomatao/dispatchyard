package modelaccount

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/protobuf/types/known/timestamppb"

	modelaccountv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/plugin/modelaccount/v1"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/resource"
	"github.com/marcelomatao/dispatchyard/internal/store/memory"
)

var now = time.Date(2026, 12, 26, 9, 0, 0, 0, time.UTC)

// fakePlugin lists the accounts a test sets.
type fakePlugin struct {
	modelaccountv1.ModelAccountClient
	accounts []*modelaccountv1.Account
	err      error
	asked    chan struct{}
}

func (f *fakePlugin) ListAccounts(context.Context, *modelaccountv1.ListAccountsRequest, ...grpc.CallOption) (*modelaccountv1.ListAccountsResponse, error) {
	if f.asked != nil {
		f.asked <- struct{}{}
	}
	return &modelaccountv1.ListAccountsResponse{Accounts: f.accounts}, f.err
}

func account(customer, name string, used ...uint64) *modelaccountv1.Account {
	a := &modelaccountv1.Account{Customer: customer, Name: name, Provider: "openai"}
	for i, u := range used {
		// In no order: the log keeps them by name.
		a.Quotas = append(a.Quotas, &modelaccountv1.Quota{Name: string(rune('z' - i)), Limit: 100, Used: u, ResetsAt: timestamppb.New(now.Add(time.Hour))})
	}
	return a
}

func head(t *testing.T, s eventlog.Store, c eventlog.CustomerID) uint64 {
	t.Helper()
	h, err := s.Head(t.Context(), c)
	if err != nil {
		t.Fatal(err)
	}
	return h.Seq
}

// Each customer's log gets its own accounts and every customer's, once for
// each change, and never another customer's.
func TestReport(t *testing.T) {
	store := memory.New()
	resources := resource.NewService(store, func() time.Time { return now })
	f := &fakePlugin{accounts: []*modelaccountv1.Account{
		account("", "shared", 10, 20), account("", "ours", 1), account("acme", "ours", 50), account("", "silent"),
	}}
	r := NewReporter(f, resources, nil)
	both := []eventlog.CustomerID{"acme", "globex"}
	used := func(c eventlog.CustomerID, name string) (n uint64, ok bool) {
		if err := resources.Read(t.Context(), c, func(v *resource.View) {
			var a resource.AccountRoom
			if a, ok = v.Account(name); ok {
				n = a.Quotas[0].Used
				if a.ReportedBy != actor || a.Provider != "openai" {
					t.Errorf("reported as %+v", a)
				}
			}
		}); err != nil {
			t.Fatal(err)
		}
		return n, ok
	}
	if err := r.Report(t.Context(), both); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		c    eventlog.CustomerID
		name string
		want uint64
	}{{"acme", "ours", 50}, {"globex", "ours", 1}, {"acme", "shared", 20}, {"globex", "shared", 20}} {
		if got, ok := used(tc.c, tc.name); !ok || got != tc.want {
			t.Errorf("%s's %s has used %d, %v; want %d", tc.c, tc.name, got, ok, tc.want)
		}
	}
	if _, ok := used("acme", "silent"); ok {
		t.Error("an account with no quota known was recorded")
	}
	before := head(t, store, "acme")
	if err := r.Report(t.Context(), both); err != nil || head(t, store, "acme") != before {
		t.Errorf("the same quotas were recorded again: %v", err)
	}
	f.accounts[2] = account("acme", "ours", 51)
	if err := r.Report(t.Context(), both); err != nil || head(t, store, "acme") != before+1 {
		t.Errorf("one change made %d events: %v", head(t, store, "acme")-before, err)
	}
	// One account that cannot be recorded does not keep the others back.
	f.accounts = []*modelaccountv1.Account{account("", "BAD NAME\n", 1), account("", "shared", 30, 30)}
	if err := r.Report(t.Context(), both); !errors.Is(err, resource.ErrInvalid) {
		t.Errorf("a name the log does not take: %v", err)
	}
	if got, _ := used("globex", "shared"); got != 30 {
		t.Errorf("globex's shared has used %d, want 30", got)
	}
}

// An account that the plugin no longer lists for a customer, or that is at
// another provider now, goes from that customer's view. One whose quotas are
// not known, as after the plugin started again, stays as it was, and so does
// one that something else reported.
func TestReportForgetsAnAccountThatIsNoLongerListed(t *testing.T) {
	store := memory.New()
	resources := resource.NewService(store, func() time.Time { return now })
	both := []eventlog.CustomerID{"acme", "globex"}
	if err := resources.ReportAccount(t.Context(), "acme", "broker", resource.Account{Name: "other", Provider: "openai"}); err != nil {
		t.Fatal(err)
	}
	f := &fakePlugin{}
	r := NewReporter(f, resources, nil)
	moved := account("", "main")
	moved.Provider = "anthropic"
	free := account("", "main")
	free.NoLimit = true
	for _, step := range []struct {
		name         string
		accounts     []*modelaccountv1.Account
		acme, globex string
	}{
		{"both", []*modelaccountv1.Account{account("", "main", 100), account("acme", "own", 100)}, "main:1 other:0 own:1", "main:1"},
		{"nothing known", []*modelaccountv1.Account{account("", "main"), account("acme", "own")}, "main:1 other:0 own:1", "main:1"},
		{"one is globex's now", []*modelaccountv1.Account{account("globex", "main", 1), account("acme", "own")}, "other:0 own:1", "main:1"},
		{"another provider", []*modelaccountv1.Account{moved}, "other:0", ""},
		{"no limit", []*modelaccountv1.Account{free}, "main:0 other:0", "main:0"},
		{"none", nil, "other:0", ""},
	} {
		f.accounts = step.accounts
		if err := r.Report(t.Context(), both); err != nil {
			t.Fatalf("%s: %v", step.name, err)
		}
		for i, want := range []string{step.acme, step.globex} {
			var got []string
			if err := resources.Read(t.Context(), both[i], func(v *resource.View) {
				for _, a := range v.Accounts() {
					got = append(got, fmt.Sprintf("%s:%d", a.Name, len(a.Quotas)))
				}
			}); err != nil {
				t.Fatal(err)
			}
			if strings.Join(got, " ") != want {
				t.Errorf("%s: %s has %v, want %s", step.name, both[i], got, want)
			}
		}
		before := head(t, store, "acme")
		if err := r.Report(t.Context(), both); err != nil || head(t, store, "acme") != before {
			t.Errorf("%s: a second report recorded something: %v", step.name, err)
		}
	}
}

// An account is for agents' model calls only when the plugin says so, and a
// change of that is recorded at once, with the quotas last known.
func TestReportSaysWhoMayUseAnAccount(t *testing.T) {
	resources := resource.NewService(memory.New(), func() time.Time { return now })
	f := &fakePlugin{}
	r := NewReporter(f, resources, nil)
	shared := func(a *modelaccountv1.Account) *modelaccountv1.Account { a.Agents = true; return a }
	for _, step := range []struct {
		account    *modelaccountv1.Account
		brokerOnly bool
	}{
		{account("", "main", 7), true}, {shared(account("", "main", 7)), false}, {account("", "main"), true}, {shared(account("", "main")), false},
	} {
		f.accounts = []*modelaccountv1.Account{step.account}
		if err := r.Report(t.Context(), []eventlog.CustomerID{"acme"}); err != nil {
			t.Fatal(err)
		}
		if err := resources.Read(t.Context(), "acme", func(v *resource.View) {
			if a, ok := v.Account("main"); !ok || a.BrokerOnly != step.brokerOnly || len(a.Quotas) != 1 || a.Quotas[0].Used != 7 {
				t.Errorf("after %v: %+v, %v", step.account, a, ok)
			}
		}); err != nil {
			t.Fatal(err)
		}
	}
}

// Run reports at once and at each tick, goes on after a failure, and ends
// with its context.
func TestRun(t *testing.T) {
	f := &fakePlugin{err: errors.New("down"), asked: make(chan struct{})}
	r := NewReporter(f, resource.NewService(memory.New(), nil), nil)
	ctx, cancel := context.WithCancel(t.Context())
	ticks, ended := make(chan time.Time), make(chan struct{})
	go func() { defer close(ended); r.Run(ctx, nil, ticks) }()
	<-f.asked
	ticks <- now
	<-f.asked
	cancel()
	<-ended
}
