package learning

import (
	"encoding/json"
	"math"
	"math/rand/v2"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/agentsession"
	"github.com/marcelomatao/dispatchyard/internal/learned"
	"github.com/marcelomatao/dispatchyard/internal/lease"
	"github.com/marcelomatao/dispatchyard/internal/resource"
	"github.com/marcelomatao/dispatchyard/internal/store/memory"
)

// desk sends calls of class review through a broker that chooses their
// models, each of which succeeds as often as truth says.
type desk struct {
	now    time.Time
	truth  map[string]float64
	rng    *rand.Rand
	leases *lease.Service
	values *learned.Service
	loop   *Models
	holder lease.Holder
}

func newDesk(t *testing.T, choice lease.ModelChoice, truth map[string]float64, seed uint64) *desk {
	t.Helper()
	d := &desk{now: time.Date(2026, 12, 26, 9, 0, 0, 0, time.UTC), truth: truth, rng: rand.New(rand.NewPCG(seed, 9))}
	clock, store := func() time.Time { return d.now }, memory.New()
	policy := lease.DefaultPolicy()
	policy.Models = map[string]lease.ModelChoice{"review": choice}
	if err := policy.Check(); err != nil {
		t.Fatal(err)
	}
	d.leases = lease.NewService(store, lease.Options{Clock: clock, Policy: policy})
	d.values, d.loop = learned.NewService(store, clock), NewModels(store, clock)
	accounts := resource.NewService(store, clock)
	for _, a := range []string{"one", "two"} {
		if err := accounts.ReportAccount(t.Context(), acme, "plugin:accounts", resource.Account{Name: a, Provider: "anthropic",
			Quotas: []resource.Quota{{Name: "tokens", Limit: 100, ResetsAt: d.now.Add(1000 * time.Hour)}}}); err != nil {
			t.Fatal(err)
		}
	}
	s, err := agentsession.New(store, agentsession.Options{Clock: clock}).Register(t.Context(), agentsession.Agent{Customer: acme, Name: "bot"}, "")
	if err != nil {
		t.Fatal(err)
	}
	d.holder = lease.Holder{Customer: acme, SessionID: s.ID, Agent: "bot", Owner: "ana"}
	return d
}

// call makes one call of level, and returns the lease it had.
func (d *desk) call(t *testing.T, level string) lease.Lease {
	t.Helper()
	d.now = d.now.Add(time.Second)
	l, err := d.leases.Request(t.Context(), d.holder, lease.Step{Kind: "model_call", Repo: "r", Command: "review", TaskClass: "review", Level: level}, lease.Amounts{})
	if err != nil || l.State != lease.Granted || l.Model == "" {
		t.Fatalf("Request = %+v, %v", l, err)
	}
	if _, err := d.leases.Start(t.Context(), acme, "agent:bot", l.ID); err != nil {
		t.Fatal(err)
	}
	outcome := lease.Failed
	if d.rng.Float64() < d.truth[l.Model] {
		outcome = lease.Succeeded
	}
	if _, err := d.leases.Outcome(t.Context(), d.holder, l.ID, outcome); err != nil {
		t.Fatal(err)
	}
	if _, err := d.leases.Release(t.Context(), d.holder, l.ID, lease.Amounts{}, lease.Change{}); err != nil {
		t.Fatal(err)
	}
	return l
}

func option(account, model string, succeeded, failed, cost float64) lease.ModelOption {
	return lease.ModelOption{Account: account, Model: model, Evaluated: lease.Record{Succeeded: succeeded, Failed: failed}, Cost: cost}
}

// Where the evaluation was wrong about two models, the calls find it out and
// move to the better one, though only a tenth of them ever explore.
func TestModelsFindTheBetterOne(t *testing.T) {
	for seed := range uint64(3) {
		d := newDesk(t, lease.ModelChoice{Learn: true, Explore: 0.1, Models: []lease.ModelOption{
			option("one", "praised", 9, 1, 1), option("two", "better", 6, 4, 1), option("two", "poor", 5, 5, 1),
		}}, map[string]float64{"praised": 0.6, "better": 0.95, "poor": 0.3}, seed)
		first, last := map[string]int{}, map[string]int{}
		for i := range 400 {
			l := d.call(t, "A")
			switch {
			case i < 20:
				first[l.Model]++
			case i >= 300:
				last[l.Model]++
			}
			if i%10 == 0 {
				if _, err := d.loop.Learn(t.Context(), acme); err != nil {
					t.Fatal(err)
				}
			}
		}
		if first["praised"] < 10 || last["better"] < 80 || last["poor"] > 10 {
			t.Errorf("seed %d: the first 20 calls went %v and the last 100 %v", seed, first, last)
		}
	}
}

// Of two models about as likely to succeed, the cheaper is chosen, but never
// one that is clearly less likely to.
func TestTheCheaperOfTwoAsGood(t *testing.T) {
	for want, cheap := range map[string]lease.ModelOption{"cheap": option("two", "cheap", 88, 12, 1), "dear": option("two", "cheap", 70, 30, 1)} {
		d := newDesk(t, lease.ModelChoice{Models: []lease.ModelOption{option("one", "dear", 90, 10, 10), cheap}}, nil, 1)
		if l := d.call(t, "C"); l.Model != want {
			t.Errorf("%+v beside the dear one: %s was chosen, want %s", cheap, l.Model, want)
		}
	}
}

// Exploring keeps to its share of the class's calls, and never happens for
// work of level C or D, of no known level, or with learning off.
func TestExploringKeepsToItsLimits(t *testing.T) {
	models := []lease.ModelOption{option("one", "best", 9, 1, 1), option("two", "new", 0, 0, 1), option("two", "newer", 0, 0, 1)}
	truth := map[string]float64{"best": 0.9, "new": 0.9, "newer": 0.9}
	for _, tc := range []struct {
		level   string
		learn   bool
		explore float64
		may     bool
	}{{"A", true, 0.1, true}, {"B", true, 0.2, true}, {"C", true, 0.2, false}, {"D", true, 0.2, false}, {"", true, 0.2, false},
		{"A", false, 0.2, false}, {"A", true, 0, false}} {
		d := newDesk(t, lease.ModelChoice{Learn: tc.learn, Explore: tc.explore, Models: models}, truth, 1)
		explored := 0
		var window []bool
		for range 200 {
			l := d.call(t, tc.level)
			window = append(window, l.Explored)
			if l.Explored {
				explored++
			}
			n := 0
			recent := window[max(0, len(window)-100):]
			for _, e := range recent {
				if e {
					n++
				}
			}
			if float64(n) > tc.explore*float64(len(recent)) {
				t.Fatalf("level %q, %v: %d of the last %d calls explored", tc.level, tc.explore, n, len(recent))
			}
		}
		if (explored > 0) != tc.may {
			t.Errorf("level %q, learn %v, share %v: %d calls explored", tc.level, tc.learn, tc.explore, explored)
		}
	}
}

// A model that failed the safety checks is never chosen, however well it
// did and whatever its calls say, nor one whose account has no quota left.
func TestAnUnsafeModelIsNeverChosen(t *testing.T) {
	unsafe := option("two", "unsafe", 1000, 0, 0.001)
	unsafe.Unsafe = true
	d := newDesk(t, lease.ModelChoice{Learn: true, Explore: 0.2, Models: []lease.ModelOption{
		unsafe, option("one", "safe", 1, 9, 100), option("gone", "no-account", 1000, 0, 0.001)}}, map[string]float64{"safe": 0.1}, 1)
	if _, err := d.values.Put(t.Context(), acme, lease.ModelsLoop, []learned.New{{Of: lease.RecordOf("review", "two", "unsafe"), Data: lease.Record{Succeeded: 1e6}, Runs: 1}}); err != nil {
		t.Fatal(err)
	}
	for range 60 {
		if l := d.call(t, "A"); l.Model != "safe" || l.Account != "one" {
			t.Fatalf("%s of %s was chosen", l.Model, l.Account)
		}
	}
}

// What is learned counts each model's calls that said how they went, a new
// version only when they say enough more.
func TestModelsCountsOutcomes(t *testing.T) {
	d := newDesk(t, lease.ModelChoice{Learn: true, Models: []lease.ModelOption{option("one", "m", 9, 1, 1)}}, map[string]float64{"m": 0.8}, 3)
	versions, calls := 0, 0
	for range 300 {
		d.call(t, "B")
		calls++
		n, err := d.loop.Learn(t.Context(), acme)
		if err != nil {
			t.Fatal(err)
		}
		versions += n
	}
	var r lease.Record
	if err := d.values.Read(t.Context(), acme, func(v *learned.View) {
		l, _ := v.Of(lease.ModelsLoop, lease.RecordOf("review", "one", "m")...)
		now, _ := l.Now()
		if err := json.Unmarshal(now.Data, &r); err != nil {
			t.Error(err)
		}
	}); err != nil {
		t.Fatal(err)
	}
	if all := r.Succeeded + r.Failed; all < 180 || all > recentCalls || math.Abs(r.Succeeded/all-0.8) > 0.1 || versions > 60 {
		t.Errorf("after %d calls: %+v in %d versions", calls, r, versions)
	}
}
