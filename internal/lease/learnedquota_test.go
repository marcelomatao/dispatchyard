package lease

import (
	"errors"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/learned"
	"github.com/marcelomatao/dispatchyard/internal/resource"
	"github.com/marcelomatao/dispatchyard/internal/store/memory"
)

func quotaReport(t *testing.T, name string, used, limit uint64, resets, at time.Time) eventlog.Event {
	t.Helper()
	e, err := resource.AccountReported(acme, "plugin:accounts", resource.Account{Name: name, Provider: "anthropic",
		Quotas: []resource.Quota{{Name: "tokens", Used: used, Limit: limit, ResetsAt: resets}}}, at)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

// A call that can wait goes to the account with the most quota that would go
// unused, and waits while there is none, a day at most. Any other call is
// admitted as if nothing were learned, whatever is.
func TestAdmitHoldsBackOnlyCallsThatCanWait(t *testing.T) {
	in := func(h float64) time.Time { return t0.Add(time.Duration(h * float64(time.Hour))) }
	type account struct {
		used   uint64 // of 100
		resets time.Time
		rate   float64 // an hour, or none learned when negative
	}
	for name, tc := range map[string]struct {
		accounts map[string]account
		asked    time.Time
		plain    string // where any other call goes
		waiting  string // where one that can wait goes
	}{
		"both use all of it":    {map[string]account{"a": {20, in(4), 20}, "b": {50, in(2), 25}}, t0, "a", ""},
		"one has some to spare": {map[string]account{"a": {20, in(4), 20}, "b": {50, in(2), 5}}, t0, "a", "b"},
		"the most to spare":     {map[string]account{"a": {20, in(4), 15}, "b": {50, in(2), 5}}, t0, "a", "b"},
		"too little to spare":   {map[string]account{"a": {20, in(4), 19}}, t0, "a", ""},
		"one that has reset":    {map[string]account{"a": {20, in(4), 20}, "b": {100, in(-1), 50}}, t0, "b", "b"},
		"one use is not known":  {map[string]account{"a": {20, in(4), 20}, "b": {50, in(2), -1}}, t0, "a", "a"},
		"a day has passed":      {map[string]account{"a": {20, in(4), 20}}, t0.Add(-CanWaitFor), "a", "a"},
		"nothing left anywhere": {map[string]account{"a": {100, in(4), 0}}, t0, "", ""},
	} {
		p := DefaultPolicy()
		p.LearnedQuota = true
		v := newView(p)
		for n, a := range tc.accounts {
			events := []eventlog.Event{quotaReport(t, n, a.used, 100, a.resets, t0.Add(-2*time.Hour))}
			if a.rate >= 0 {
				events = append(events, learnedOf(t, QuotaLoop, RateOf(n, "tokens"), Rate{AnHour: a.rate}, t0))
			}
			applyAll(t, v, events)
		}
		l := leaseOf("l", "x", "model_call", Amounts{})
		l.RequestedAt = tc.asked
		if d := v.admit(l, t0); d.account != tc.plain {
			t.Errorf("%s: a call goes to %q (%s), want %q", name, d.account, d.reason, tc.plain)
		}
		l.Step.CanWait = true
		if d := v.admit(l, t0); d.account != tc.waiting || (d.account == "" && d.reason == "") {
			t.Errorf("%s: one that can wait goes to %q (%s), want %q", name, d.account, d.reason, tc.waiting)
		}
		v.policy.LearnedQuota = false
		if d := v.admit(l, t0); d.account != tc.plain {
			t.Errorf("%s: with the policy off, one that can wait goes to %q, want %q", name, d.account, tc.plain)
		}
	}
}

// A call that can wait never goes to an account that is for the broker's own
// calls alone, nor waits by its quotas.
func TestCallsThatCanWaitLeaveTheBrokersOwnAccounts(t *testing.T) {
	p := DefaultPolicy()
	p.LearnedQuota = true
	v := newView(p)
	own, err := resource.AccountReported(acme, "plugin:accounts", resource.Account{Name: "own", Provider: "anthropic", BrokerOnly: true,
		Quotas: []resource.Quota{{Name: "tokens", Limit: 100, ResetsAt: t0.Add(time.Hour)}}}, t0)
	if err != nil {
		t.Fatal(err)
	}
	applyAll(t, v, []eventlog.Event{own,
		quotaReport(t, "shared", 20, 100, t0.Add(4*time.Hour), t0.Add(-time.Hour)),
		learnedOf(t, QuotaLoop, RateOf("shared", "tokens"), Rate{AnHour: 20}, t0)})
	l := leaseOf("l", "x", "model_call", Amounts{})
	l.RequestedAt, l.Step.CanWait = t0, true
	if d := v.admit(l, t0); d.account != "" || d.reason != reasonWaits {
		t.Errorf("it goes to %q (%s), want it to wait", d.account, d.reason)
	}
}

// Nobody waits behind a call that is held back, and it goes once the day is
// over.
func TestNobodyWaitsBehindACallThatCanWait(t *testing.T) {
	store, clock := memory.New(), &testClock{now: t0}
	p := DefaultPolicy()
	p.LearnedQuota = true
	svc := NewService(store, Options{Clock: clock.Now, Policy: p})
	h := session(t, store, clock, "build-bot")
	if err := resource.NewService(store, clock.Now).ReportAccount(t.Context(), acme, "plugin:accounts", resource.Account{Name: "a", Provider: "anthropic",
		Quotas: []resource.Quota{{Name: "tokens", Used: 10, Limit: 100, ResetsAt: t0.Add(48 * time.Hour)}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := learned.NewService(store, clock.Now).Put(t.Context(), acme, QuotaLoop, []learned.New{{Of: RateOf("a", "tokens"), Data: Rate{AnHour: 50}, Runs: 10}}); err != nil {
		t.Fatal(err)
	}
	call := Step{Kind: "model_call", Repo: "r", Command: "c"}
	waiting := call
	waiting.CanWait = true
	held, err := svc.Request(t.Context(), h, waiting, Amounts{})
	if err != nil || held.State != Queued || held.Reason != reasonWaits {
		t.Fatalf("a call that can wait: %+v, %v", held, err)
	}
	if l, err := svc.Request(t.Context(), h, call, Amounts{}); err != nil || l.State != Granted {
		t.Errorf("a call after it: %+v, %v; want granted at once", l, err)
	}
	if n, err := svc.Admit(t.Context(), acme); err != nil || n != 0 {
		t.Errorf("Admit = %d, %v; want it still held", n, err)
	}
	clock.Advance(CanWaitFor)
	if n, err := svc.Admit(t.Context(), acme); err != nil || n != 1 {
		t.Errorf("Admit after a day = %d, %v; want it granted", n, err)
	}
}

// Calls that can wait take none of the queue's places from other steps, nor
// the other way round, and have limits of their own for each agent and
// customer, also once they waited a day.
func TestCallsThatCanWaitHaveLimitsOfTheirOwn(t *testing.T) {
	store, clock := memory.New(), &testClock{now: t0}
	p := DefaultPolicy()
	p.LearnedQuota, p.QueuedPerAgent, p.QueuedPerCustomer = true, 2, 3
	svc := NewService(store, Options{Clock: clock.Now, Policy: p})
	one, two := session(t, store, clock, "build-bot"), session(t, store, clock, "test-bot")
	waiting := Step{Kind: "model_call", Repo: "r", Command: "c", CanWait: true}
	ask := func(h Holder, s Step, full bool) {
		t.Helper()
		l, err := svc.Request(t.Context(), h, s, Amounts{})
		if full && !errors.Is(err, ErrQueueFull) || !full && (err != nil || l.State != Queued) {
			t.Fatalf("%s's %s: %+v, %v; want refused: %v", h.Agent, s.Kind, l, err, full)
		}
	}
	ask(one, waiting, false)
	ask(one, waiting, false)
	ask(one, waiting, true) // its own most
	ask(two, waiting, false)
	ask(two, waiting, true) // the customer's most
	clock.Advance(CanWaitFor + time.Hour)
	one, two = session(t, store, clock, "build-bot"), session(t, store, clock, "test-bot")
	ask(one, testStep(), false)
	ask(one, testStep(), false)
	ask(one, testStep(), true)
	ask(two, testStep(), false)
	ask(two, testStep(), true)
	ask(two, waiting, true)
}

// An account with quota to spare, or whose quotas have reset since it
// reported, takes one of the calls held back, and the next only once it has
// reported again. Other calls go as ever.
func TestOneHeldCallForEachReport(t *testing.T) {
	store, clock := memory.New(), &testClock{now: t0}
	p := DefaultPolicy()
	p.LearnedQuota, p.PerAgent = true, 32
	svc, accounts := NewService(store, Options{Clock: clock.Now, Policy: p}), resource.NewService(store, clock.Now)
	h := session(t, store, clock, "build-bot")
	resets := t0.Add(2 * time.Hour)
	report := func(used uint64) {
		t.Helper()
		if err := accounts.ReportAccount(t.Context(), acme, "plugin:accounts", resource.Account{Name: "a", Provider: "anthropic",
			Quotas: []resource.Quota{{Name: "tokens", Used: used, Limit: 100, ResetsAt: resets}}}); err != nil {
			t.Fatal(err)
		}
	}
	report(90)
	if _, err := learned.NewService(store, clock.Now).Put(t.Context(), acme, QuotaLoop, []learned.New{{Of: RateOf("a", "tokens"), Data: Rate{AnHour: 10}, Runs: 10}}); err != nil {
		t.Fatal(err)
	}
	call := Step{Kind: "model_call", Repo: "r", Command: "c", CanWait: true}
	for range 5 {
		if l, err := svc.Request(t.Context(), h, call, Amounts{}); err != nil || l.State != Queued {
			t.Fatalf("with nothing to spare: %+v, %v", l, err)
		}
	}
	admit := func(when string, want int) {
		t.Helper()
		clock.Advance(time.Minute)
		if n, err := svc.Admit(t.Context(), acme); err != nil || n != want {
			t.Errorf("%s: %d of the calls held back went, %v; want %d", when, n, err, want)
		}
	}
	report(10)
	admit("with quota to spare", 1)
	admit("before the next report", 0)
	report(11)
	admit("after it", 1)
	clock.Advance(3 * time.Hour)
	report(100) // of quotas that have reset
	admit("once they have reset", 1)
	admit("before a report since", 0)
	call.CanWait = false
	if l, err := svc.Request(t.Context(), h, call, Amounts{}); err != nil || l.State != Granted {
		t.Errorf("another call: %+v, %v; want granted", l, err)
	}
}
