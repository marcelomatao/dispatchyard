package learning

import (
	"encoding/json"
	"fmt"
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
// models, from its agents in turn. Each succeeds as often as truth says.
type desk struct {
	now    time.Time
	truth  map[string]float64
	rng    *rand.Rand
	leases *lease.Service
	values *learned.Service
	loop   *Models
	agents []lease.Holder
	calls  int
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
	d.values, d.loop = learned.NewService(store, clock), NewModels(store, clock, policy)
	accounts := resource.NewService(store, clock)
	for _, a := range []string{"one", "two"} {
		if err := accounts.ReportAccount(t.Context(), acme, "plugin:accounts", resource.Account{Name: a, Provider: "anthropic",
			Quotas: []resource.Quota{{Name: "tokens", Limit: 100, ResetsAt: d.now.Add(1000 * time.Hour)}}}); err != nil {
			t.Fatal(err)
		}
	}
	for i := range 6 {
		name := fmt.Sprintf("bot-%d", i)
		s, err := agentsession.New(store, agentsession.Options{Clock: clock}).Register(t.Context(), agentsession.Agent{Customer: acme, Name: name}, "")
		if err != nil {
			t.Fatal(err)
		}
		d.agents = append(d.agents, lease.Holder{Customer: acme, SessionID: s.ID, Agent: name, Owner: "ana"})
	}
	return d
}

// call makes one call of level, and returns the lease it had.
func (d *desk) call(t *testing.T, level string) lease.Lease {
	t.Helper()
	d.now = d.now.Add(time.Second)
	h := d.agents[d.calls%len(d.agents)]
	d.calls++
	l, err := d.leases.Request(t.Context(), h, lease.Step{Kind: "model_call", Repo: "r", Command: "review", TaskClass: "review", Level: level}, lease.Amounts{})
	if err != nil || l.State != lease.Granted || l.Model == "" {
		t.Fatalf("Request = %+v, %v", l, err)
	}
	if _, err := d.leases.Start(t.Context(), acme, "agent:"+h.Agent, l.ID); err != nil {
		t.Fatal(err)
	}
	outcome := lease.Failed
	if d.rng.Float64() < d.truth[l.Model] {
		outcome = lease.Succeeded
	}
	if _, err := d.leases.Outcome(t.Context(), h, l.ID, outcome); err != nil {
		t.Fatal(err)
	}
	if _, err := d.leases.Release(t.Context(), h, l.ID, lease.Amounts{}, lease.Change{}); err != nil {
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

// One agent's calls weigh at most a fifth of the team's evaluation and
// everyone's calls together, however many it makes, and take at most a fifth
// of the calls of a model that count.
func TestOneAgentsCallsWeighAFifthAtMost(t *testing.T) {
	at := time.Date(2026, 12, 26, 0, 0, 0, 0, time.UTC)
	every := func(call) bool { return true }
	for name, tc := range map[string]struct {
		evaluated float64
		calls     []int     // each agent's, to a model of its own
		want      []float64 // what each agent's weigh
	}{
		"one agent":                           {40, []int{30}, []float64{10}},
		"one agent with few calls":            {40, []int{7}, []float64{7}},
		"one agent and no evaluation":         {0, []int{30}, []float64{0}},
		"one of two has most of them":         {10, []int{40, 2}, []float64{3, 2}},
		"three that have":                     {10, []int{40, 40, 40}, []float64{5, 5, 5}},
		"five alike":                          {0, []int{30, 30, 30, 30, 30}, []float64{30, 30, 30, 30, 30}},
		"one of six has most of them":         {0, []int{40, 5, 5, 5, 5, 5}, []float64{6.25, 5, 5, 5, 5, 5}},
		"more calls than count for one agent": {1000, []int{300}, []float64{recentCalls / agentShare}},
	} {
		calls := map[string][]call{}
		for i, n := range tc.calls {
			agent := fmt.Sprint(i)
			for range n {
				calls[agent] = append(calls[agent], call{at: at, agent: agent})
			}
		}
		rs, _ := records(calls, tc.evaluated, every)
		for i, want := range tc.want {
			if got := rs[fmt.Sprint(i)].Succeeded; math.Abs(got-want) > 0.01 {
				t.Errorf("%s: agent %d's %d calls weigh %v, want %v", name, i, tc.calls[i], got, want)
			}
		}
	}
	// One agent's many calls after them leave the others' in the count.
	var cs []call
	for i := range 6 {
		for range 30 {
			cs = append(cs, call{at: at, agent: fmt.Sprint(i)})
		}
	}
	for range 1000 {
		cs = append(cs, call{at: at, agent: "busy", failed: true})
	}
	rs, runs := records(map[string][]call{"m": cs}, 0, every)
	if r := rs["m"]; runs["m"] != recentCalls || r.Failed != 40 || r.Succeeded != 160 {
		t.Errorf("%d calls count, as %+v; want the busy agent's 40 and 160 others", runs["m"], r)
	}
}

// How calls of level A and B went tells nothing for one of level C or D: that
// goes by the evaluation and the calls of level C and D.
func TestCallsOfLevelCAndDLearnFromTheirOwn(t *testing.T) {
	d := newDesk(t, lease.ModelChoice{Learn: true, Models: []lease.ModelOption{option("one", "praised", 18, 2, 1), option("two", "second", 16, 4, 1)}},
		map[string]float64{"second": 1}, 1)
	calls := func(level string, n int) (last string) {
		t.Helper()
		for range n {
			last = d.call(t, level).Model
			if _, err := d.loop.Learn(t.Context(), acme); err != nil {
				t.Fatal(err)
			}
		}
		return last
	}
	if m := calls("B", 60); m != "second" {
		t.Errorf("after 60 calls of level B, one goes to %s, want second: every one to praised failed", m)
	}
	for _, level := range []string{"C", "D"} {
		if m := calls(level, 1); m != "praised" {
			t.Errorf("the first call of level %s goes to %s, want praised, as evaluated", level, m)
		}
	}
	if m := calls("D", 60); m != "second" {
		t.Errorf("after 60 calls of level D, one goes to %s, want second", m)
	}
	if m := calls("C", 1); m != "second" {
		t.Errorf("then one of level C goes to %s, want second", m)
	}
}
