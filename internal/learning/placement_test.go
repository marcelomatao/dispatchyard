package learning

import (
	"encoding/json"
	"fmt"
	"math"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/agentsession"
	"github.com/marcelomatao/dispatchyard/internal/identity/role"
	"github.com/marcelomatao/dispatchyard/internal/learned"
	"github.com/marcelomatao/dispatchyard/internal/lease"
	"github.com/marcelomatao/dispatchyard/internal/resource"
	"github.com/marcelomatao/dispatchyard/internal/store/memory"
)

// yard runs steps on the machines it is told, on a clock of its own.
type yard struct {
	now    time.Time
	leases *lease.Service
	values *learned.Service
	loop   *Placement
	report func(t *testing.T, only string)
	holder lease.Holder
}

// newYard has three machines: roomy has the most memory free, then slow, then
// fast. report reports them all, or, given one, the others as full.
func newYard(t *testing.T) *yard {
	t.Helper()
	y := &yard{now: time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)}
	clock, store := func() time.Time { return y.now }, memory.New()
	policy := lease.DefaultPolicy()
	policy.LearnedPlacement = []string{"test"}
	y.leases = lease.NewService(store, lease.Options{Clock: clock, Policy: policy})
	y.values, y.loop = learned.NewService(store, clock), NewPlacement(store, clock)
	machines := resource.NewService(store, clock)
	y.report = func(t *testing.T, only string) {
		t.Helper()
		for name, free := range map[string]uint64{"fast": 100 * gib, "slow": 110 * gib, "roomy": 120 * gib} {
			if only != "" && name != only {
				free = gib // tight, so it gets nothing
			}
			if err := machines.ReportMachine(t.Context(), acme, "node:"+name, resource.Machine{Name: name,
				Memory: resource.Amount{Total: 200 * gib, Free: free}, Disk: resource.Amount{Total: 900 * gib, Free: 800 * gib}}); err != nil {
				t.Fatal(err)
			}
		}
	}
	s, err := agentsession.New(store, agentsession.Options{Clock: clock}).Register(t.Context(), agentsession.Agent{Customer: acme, Name: "bot"}, "")
	if err != nil {
		t.Fatal(err)
	}
	y.holder = lease.Holder{Customer: acme, SessionID: s.ID, Agent: "bot", Owner: "ana"}
	return y
}

// run runs step n of kind on machine, or where the broker puts it for "",
// for took, and returns where it ran.
func (y *yard) run(t *testing.T, n int, kind, machine string, took time.Duration, outcome string) string {
	t.Helper()
	y.report(t, machine)
	l, err := y.leases.Request(t.Context(), y.holder, lease.Step{Kind: kind, Repo: "acme/shop", Command: fmt.Sprintf("step %d", n)}, lease.Amounts{})
	if err != nil || l.State != lease.Granted || machine != "" && l.Machine != machine {
		t.Fatalf("Request for %q = %+v, %v", machine, l, err)
	}
	if _, _, err := y.leases.StartOn(t.Context(), acme, l.Machine, l.ID, ""); err != nil {
		t.Fatal(err)
	}
	y.now = y.now.Add(took)
	if err := y.leases.OutcomeOn(t.Context(), acme, "ssh", l.Machine, l.ID, outcome); err != nil {
		t.Fatal(err)
	}
	if _, err := y.leases.Release(t.Context(), y.holder, l.ID, lease.Amounts{}, lease.Change{}); err != nil {
		t.Fatal(err)
	}
	return l.Machine
}

func (y *yard) pace(t *testing.T, machine string) (lease.Pace, bool) {
	t.Helper()
	var p lease.Pace
	var ok bool
	if err := y.values.Read(t.Context(), acme, func(v *learned.View) {
		l, _ := v.Of(lease.PlacementLoop, lease.PaceOf(machine, "test")...)
		var now learned.Value
		if now, ok = l.Now(); ok {
			if err := json.Unmarshal(now.Data, &p); err != nil {
				t.Error(err)
			}
		}
	}); err != nil {
		t.Fatal(err)
	}
	return p, ok
}

func runsOf(machine string, n int, seconds float64, failEvery int, at time.Time) []ran {
	var out []ran
	for i := range n {
		out = append(out, ran{machine: machine, kind: "test", step: fmt.Sprintf("step %d", i%3), at: at.Add(time.Duration(i) * time.Second),
			seconds: seconds * float64(1+i%3), failed: failEvery > 0 && i%failEvery == 0})
	}
	return out
}

// A machine's pace compares it with the others on the same steps, whatever
// mix of steps each ran, with older runs counting less. A machine with few
// runs, or whose steps ran nowhere else, has none.
func TestPaces(t *testing.T) {
	at := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	find := func(ps []paced, machine string) (paced, bool) {
		for _, p := range ps {
			if p.of.machine == machine {
				return p, true
			}
		}
		return paced{}, false
	}
	runs := append(append(runsOf("fast", 30, 1, 0, at), runsOf("slow", 30, 4, 0, at)...), runsOf("new", MinRuns-1, 1, 0, at)...)
	alone := runsOf("alone", 30, 9, 1, at)
	for i := range alone {
		alone[i].step = "its own"
	}
	ps := paces(append(runs, alone...))
	fast, _ := find(ps, "fast")
	slow, _ := find(ps, "slow")
	if ratio := slow.pace.Slowness / fast.pace.Slowness; math.Abs(ratio-4) > 0.1 || fast.runs != 30 || slow.pace.Failed != 0 {
		t.Errorf("fast %+v, slow %+v; want 4 times", fast, slow)
	}
	for _, name := range []string{"new", "alone"} {
		if p, ok := find(ps, name); ok {
			t.Errorf("%s has a pace: %+v", name, p)
		}
	}
	// One that fails half the time, beside one that never does.
	ps = paces(append(runsOf("clean", 30, 1, 0, at), runsOf("flaky", 30, 1, 2, at)...))
	clean, _ := find(ps, "clean")
	flaky, _ := find(ps, "flaky")
	if clean.pace.Failed != 0 || math.Abs(flaky.pace.Failed-0.25) > 0.02 {
		t.Errorf("clean %+v, flaky %+v; want a quarter more than usual", clean, flaky)
	}
	// Steps that fail everywhere say nothing of a machine.
	ps = paces(append(runsOf("a", 30, 1, 2, at), runsOf("b", 30, 1, 2, at)...))
	if a, _ := find(ps, "a"); a.pace.Failed != 0 {
		t.Errorf("a step that fails everywhere counts against a: %+v", a)
	}
	// A machine that was slow a month ago and is fast now.
	mended := append(runsOf("mended", 20, 4, 0, at.Add(-28*24*time.Hour)), runsOf("mended", 20, 1, 0, at)...)
	ps = paces(append(mended, runsOf("fast", 40, 1, 0, at)...))
	if m, _ := find(ps, "mended"); m.pace.Slowness > 1.2 {
		t.Errorf("a mended machine: %+v", m)
	}
}

// Steps go to the machine that runs them fast, once enough runs say so, and
// only for the kinds whose learned placement is in use. A pace that nobody
// renewed for a week counts no more.
func TestStepsGoWhereTheyRunBest(t *testing.T) {
	y := newYard(t)
	if m := y.run(t, 0, "test", "", time.Second, lease.Succeeded); m != "roomy" {
		t.Fatalf("with nothing learned a step ran on %s, want where the most memory is left", m)
	}
	for i := range 12 {
		y.run(t, i%3, "test", "fast", 10*time.Second, lease.Succeeded)
		y.run(t, i%3, "test", "slow", 40*time.Second, lease.Succeeded)
		y.run(t, i%3, "test", "roomy", 40*time.Second, lease.Succeeded)
	}
	if n, err := y.loop.Learn(t.Context(), acme); err != nil || n != 3 {
		t.Fatalf("Learn = %d, %v; want three paces", n, err)
	}
	if n, err := y.loop.Learn(t.Context(), acme); err != nil || n != 0 {
		t.Errorf("Learn again = %d, %v; want nothing new", n, err)
	}
	fast, _ := y.pace(t, "fast")
	slow, _ := y.pace(t, "slow")
	if fast.Slowness >= slow.Slowness/3 {
		t.Errorf("fast %+v, slow %+v", fast, slow)
	}
	if m := y.run(t, 1, "test", "", time.Second, lease.Succeeded); m != "fast" {
		t.Errorf("a test ran on %s, want fast", m)
	}
	if m := y.run(t, 1, "build", "", time.Second, lease.Succeeded); m != "roomy" {
		t.Errorf("a build, whose placement is not in use, ran on %s, want roomy", m)
	}
	admin := role.NewIdentity("root@example.test", role.LevelD, role.Admin)
	if err := y.values.RollBack(t.Context(), admin, acme, lease.PlacementLoop, lease.PaceOf("fast", "test"), 1); err != nil {
		t.Fatal(err)
	}
	if _, ok := y.pace(t, "fast"); ok {
		t.Error("a pace rolled back is still in force")
	}
	if n, err := y.loop.Learn(t.Context(), acme); err != nil {
		t.Fatal(err)
	} else if _, ok := y.pace(t, "fast"); ok {
		t.Errorf("it was learned again from the runs before: %d", n)
	}
	y.now = y.now.Add(lease.PaceLasts + time.Hour)
	if m := y.run(t, 1, "test", "", time.Second, lease.Succeeded); m != "roomy" {
		t.Errorf("with paces a week old a test ran on %s, want roomy", m)
	}
}
