package lease

import (
	"fmt"
	"math"
	"math/rand/v2"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/resource"
)

func choiceOf(models ...ModelOption) ModelChoice {
	return ModelChoice{Learn: true, Explore: 0.2, Models: models}
}

// The same lease always gets the same model, so what a restart or another
// broker decides is what was decided before, and a class with no account to
// use waits.
func TestTheSameCallGetsTheSameModel(t *testing.T) {
	p := DefaultPolicy()
	p.Models = map[string]ModelChoice{"review": choiceOf(
		ModelOption{Account: "a", Model: "m1", Cost: 1}, ModelOption{Account: "a", Model: "m2", Cost: 1}, ModelOption{Account: "b", Model: "m3", Cost: 1})}
	v := newView(p)
	call := leaseOf("l", "x", "model_call", Amounts{})
	call.Step.TaskClass, call.Step.Level = "review", "A"
	if d := v.admit(call, t0); d.account != "" || d.reason == "" {
		t.Errorf("with no account reported: %+v", d)
	}
	applyAll(t, v, []eventlog.Event{quotaReport(t, "a", 1, 100, t0.Add(time.Hour), t0), quotaReport(t, "b", 100, 100, t0.Add(time.Hour), t0)})
	for i := range 50 {
		call.ID = "lse_" + string(rune('A'+i))
		first := v.admit(call, t0)
		if first.account != "a" || first.model == "m3" || first.model == "" {
			t.Fatalf("%s went to %+v; want a model whose account has quota", call.ID, first)
		}
		for range 3 {
			if again := v.admit(call, t0); again != first {
				t.Fatalf("%s went to %+v, then to %+v", call.ID, first, again)
			}
		}
	}
	other := call
	other.Step.TaskClass = "another"
	if d := v.admit(other, t0); d.account != "a" || d.model != "" {
		t.Errorf("a class the policy does not choose for: %+v", d)
	}
}

// A model whose account only the broker's own calls may use is not chosen for
// any other call.
func TestModelsOfTheBrokersOwnAccountsAreNotChosen(t *testing.T) {
	p := DefaultPolicy()
	p.Models = map[string]ModelChoice{"review": {Models: []ModelOption{
		{Account: "own", Model: "m1", Cost: 1}, {Account: "shared", Model: "m2", Cost: 50}}}}
	v := newView(p)
	own, err := resource.AccountReported(acme, "plugin:accounts", resource.Account{Name: "own", Provider: "anthropic", BrokerOnly: true}, t0)
	if err != nil {
		t.Fatal(err)
	}
	call := leaseOf("l", "x", "model_call", Amounts{})
	call.Step.TaskClass, call.Step.Level = "review", "A"
	applyAll(t, v, []eventlog.Event{own})
	if d := v.admit(call, t0); d.account != "" || d.reason == "" {
		t.Errorf("with the broker's own account alone: %+v", d)
	}
	applyAll(t, v, []eventlog.Event{quotaReport(t, "shared", 1, 100, t0.Add(time.Hour), t0)})
	if d := v.admit(call, t0); d.account != "shared" || d.model != "m2" {
		t.Errorf("with a shared one too: %+v", d)
	}
}

// A call that can wait of a class whose model the broker chooses is held back
// for quota to spare of the accounts of that class's models alone, and goes
// to one that has it, though the best model is another account's.
func TestACallOfAClassWaitsForItsOwnAccounts(t *testing.T) {
	unsafe := ModelOption{Account: "unsafe", Model: "m", Cost: 1, Unsafe: true}
	// Each account has used 10 of 100, and quota resets in 10 hours.
	const none, some, unknown = 50, 5, -1 // used an hour, so what there is to spare
	for name, tc := range map[string]struct {
		rates map[string]float64
		model string // the one it goes to; empty when it waits
	}{
		"none of its accounts has any to spare":     {map[string]float64{"best": none, "next": none}, ""},
		"another account has, that it cannot use":   {map[string]float64{"best": none, "next": none, "other": some, "unsafe": some}, ""},
		"only the best model's has":                 {map[string]float64{"best": some, "next": none}, "best"},
		"only the next model's has":                 {map[string]float64{"best": none, "next": some}, "next"},
		"both have":                                 {map[string]float64{"best": some, "next": some}, "best"},
		"the use of one is not known":               {map[string]float64{"best": none, "next": unknown}, "best"},
		"the use of one it cannot use is not known": {map[string]float64{"best": none, "next": some, "other": unknown}, "next"},
	} {
		p := DefaultPolicy()
		p.LearnedQuota, p.Models = true, map[string]ModelChoice{"review": {Models: []ModelOption{unsafe,
			{Account: "best", Model: "best", Evaluated: Record{Succeeded: 90, Failed: 10}, Cost: 1},
			{Account: "next", Model: "next", Evaluated: Record{Succeeded: 50, Failed: 50}, Cost: 1}}}}
		v := newView(p)
		for account, rate := range tc.rates {
			events := []eventlog.Event{quotaReport(t, account, 10, 100, t0.Add(10*time.Hour), t0)}
			if rate >= 0 {
				events = append(events, learnedOf(t, QuotaLoop, RateOf(account, "tokens"), Rate{AnHour: rate}, t0))
			}
			applyAll(t, v, events)
		}
		call := leaseOf("l", "x", "model_call", Amounts{})
		call.Step.TaskClass, call.RequestedAt = "review", t0
		if d := v.admit(call, t0); d.model != "best" {
			t.Errorf("%s: a call that does not wait: %+v", name, d)
		}
		call.Step.CanWait = true
		if d := v.admit(call, t0); d.model != tc.model || (d.reason == reasonWaits) != (tc.model == "") {
			t.Errorf("%s: one that can wait: %+v, want %q", name, d, tc.model)
		}
	}
}

func TestModelChoicesThatCannotBe(t *testing.T) {
	good := ModelOption{Account: "a", Model: "m", Cost: 1}
	edit := func(f func(*ModelOption)) ModelOption { o := good; f(&o); return o }
	for name, c := range map[string]ModelChoice{
		"no models": {}, "one twice": choiceOf(good, good), "no account": choiceOf(edit(func(o *ModelOption) { o.Account = "" })),
		"a name with a space": choiceOf(edit(func(o *ModelOption) { o.Model = "a b" })), "no cost": choiceOf(edit(func(o *ModelOption) { o.Cost = 0 })),
		"a cost that is no number": choiceOf(edit(func(o *ModelOption) { o.Cost = math.NaN() })),
		"a negative count":         choiceOf(edit(func(o *ModelOption) { o.Evaluated.Failed = -1 })),
		"only unsafe ones":         choiceOf(edit(func(o *ModelOption) { o.Unsafe = true })),
		"too much exploring":       {Models: []ModelOption{good}, Explore: MaxExplore + 0.01},
	} {
		p := DefaultPolicy()
		p.Models = map[string]ModelChoice{"review": c}
		if p.Check() == nil {
			t.Errorf("%s passed", name)
		}
	}
	p := DefaultPolicy()
	p.Models = map[string]ModelChoice{"Code Review": choiceOf(good)}
	if p.Check() == nil {
		t.Error("a class that is no class passed")
	}
}

// The best model for a call of level C or D goes by what was learned of the
// calls of those levels, and for any other by all of them.
func TestTheRecordThatACallGoesBy(t *testing.T) {
	p := DefaultPolicy()
	p.Models = map[string]ModelChoice{"review": {Learn: true, Models: []ModelOption{
		{Account: "a", Model: "m1", Evaluated: Record{Succeeded: 9, Failed: 1}, Cost: 1}, {Account: "a", Model: "m2", Evaluated: Record{Succeeded: 8, Failed: 2}, Cost: 1}}}}
	v := newView(p)
	applyAll(t, v, []eventlog.Event{quotaReport(t, "a", 1, 100, t0.Add(time.Hour), t0),
		learnedOf(t, ModelsLoop, RecordOf("review", "a", "m1"), ModelRecord{Record: Record{Failed: 30}, High: Record{Succeeded: 10}}, t0)})
	for level, want := range map[string]string{"A": "m2", "B": "m2", "": "m2", "C": "m1", "D": "m1"} {
		call := leaseOf("l", "x", "model_call", Amounts{})
		call.Step.TaskClass, call.Step.Level = "review", level
		if d := v.admit(call, t0); d.model != want {
			t.Errorf("level %q: %+v, want %s", level, d, want)
		}
	}
}

// What the view keeps of the calls that explored says the same as all the
// leases do, also once restored, and is no longer than what it is a share of.
func TestExploredCallsAreCountedAsTheLeasesHaveThem(t *testing.T) {
	v, rng := NewView(), rand.New(rand.NewPCG(4, 2))
	count := func(class string) (calls, explored int) {
		var last []Lease
		for _, l := range v.Leases() {
			if l.Step.TaskClass == class && l.Model != "" {
				last = append(last, l)
			}
		}
		last = last[max(0, len(last)-(exploreOver-1)):]
		for _, l := range last {
			if l.Explored {
				explored++
			}
		}
		return len(last), explored
	}
	yes := 0
	for i := range 600 {
		at := t0.Add(time.Duration(i) * time.Second)
		id, class := fmt.Sprintf("l%d", i), []string{"review", "summary"}[rng.IntN(2)]
		step := Step{Kind: "model_call", Repo: "r", Command: "c", TaskClass: class}
		d := decision{account: "a", model: "m", explored: rng.IntN(8) == 0}
		if rng.IntN(5) == 0 {
			d.model, d.explored = "", false // its agent chose
		}
		applyAll(t, v, []eventlog.Event{requested(buildBot(), id, step, Amounts{}, "", at), granted(acme, id, d, at.Add(time.Hour), at)})
		if i == 400 {
			b, err := v.Snapshot()
			if err != nil {
				t.Fatal(err)
			}
			v = NewView()
			if err := v.Restore(b); err != nil {
				t.Fatal(err)
			}
		}
		calls, explored := count(class)
		for _, share := range []float64{0, 0.1, 0.12, 0.15, 0.2} {
			got, want := v.mayExplore(class, share), float64(explored+1) <= share*float64(calls+1)
			if got != want {
				t.Fatalf("after %d calls, a share of %v of %s: %v, want %v", i+1, share, class, got, want)
			}
			if got {
				yes++
			}
		}
		if n := len(v.explored[class]); n >= exploreOver {
			t.Fatalf("%d calls of %s are kept, want under %d", n, class, exploreOver)
		}
	}
	if yes < 300 || yes > 2700 {
		t.Errorf("%d of 3000 answers were yes: too few or too many to tell anything", yes)
	}
}

// The draws have the beta distribution's mean and spread.
func TestBeta(t *testing.T) {
	rng := rand.New(rand.NewPCG(1, 2))
	for _, ab := range [][2]float64{{1, 1}, {9, 3}, {50, 50}} {
		a, b, sum, squares := ab[0], ab[1], 0.0, 0.0
		const n = 20000
		for range n {
			x := beta(rng, a, b)
			if x < 0 || x > 1 {
				t.Fatalf("beta(%v, %v) = %v", a, b, x)
			}
			sum, squares = sum+x, squares+x*x
		}
		mean, variance := sum/n, squares/n-(sum/n)*(sum/n)
		if want := a / (a + b); math.Abs(mean-want) > 0.01 {
			t.Errorf("beta(%v, %v) has mean %.3f, want %.3f", a, b, mean, want)
		}
		if want := a * b / ((a + b) * (a + b) * (a + b + 1)); math.Abs(variance-want) > want/10 {
			t.Errorf("beta(%v, %v) has variance %.5f, want %.5f", a, b, variance, want)
		}
	}
}
