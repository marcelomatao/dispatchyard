package learning

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/learned"
	"github.com/marcelomatao/dispatchyard/internal/lease"
)

const (
	// halfLife is how much older a run is than another that counts twice
	// as much.
	halfLife = 7 * 24 * time.Hour
	// paceRefresh is how old a pace may get before a run since renews it,
	// though it is much the same.
	paceRefresh = 24 * time.Hour
	// paceMoves is how much of a change in either number is worth a new
	// version.
	paceMoves = 0.1
)

// Placement learns how each machine runs each kind of step, from the steps
// that ran on it and on other machines too: how long the ones that did not
// fail took, against what is usual for the same step, and how many more
// failed there than elsewhere. Older runs count less.
type Placement struct {
	leases *lease.Service
	values *learned.Service
	clock  func() time.Time
}

// NewPlacement returns the loop on store.
func NewPlacement(store eventlog.Store, clock func() time.Time) *Placement {
	if clock == nil {
		clock = time.Now
	}
	return &Placement{leases: lease.NewService(store, lease.Options{Clock: clock}), values: learned.NewService(store, clock), clock: clock}
}

// ReadLog is Reader's.
func (p *Placement) ReadLog(ctx context.Context, c eventlog.CustomerID) error {
	return readLog(ctx, c, p.leases, p.values)
}

// Name is lease.PlacementLoop.
func (*Placement) Name() string { return lease.PlacementLoop }

// ran is one run of a step on a machine. seconds is 0 for a run whose time
// says nothing: it failed, or only its agent said that it had ended.
type ran struct {
	machine, kind, step string
	at                  time.Time
	seconds             float64
	failed              bool
}

// Learn is Loop's.
func (p *Placement) Learn(ctx context.Context, c eventlog.CustomerID) (int, error) {
	var runs []ran
	if err := p.leases.Read(ctx, c, func(v *lease.View) {
		for _, l := range v.Leases() {
			if l.Machine == "" || l.EndedAt.IsZero() {
				continue
			}
			r := ran{machine: l.Machine, kind: l.Step.Kind, step: strings.Join(lease.SizeOf(l.Step), "\x00"),
				at: l.EndedAt, failed: l.Outcome == lease.Failed}
			if l.EndSeenAt.After(l.StartedAt) && !r.failed {
				r.seconds = l.EndSeenAt.Sub(l.StartedAt).Seconds()
			}
			runs = append(runs, r)
		}
	}); err != nil {
		return 0, fmt.Errorf("placement: read the leases: %w", err)
	}
	var out []learned.New
	if err := p.values.Read(ctx, c, func(v *learned.View) {
		// A rollback of one pace leaves the runs before it to the others.
		known := func(r ran) learned.Learned {
			l, _ := v.Of(lease.PlacementLoop, lease.PaceOf(r.machine, r.kind)...)
			return l
		}
		for _, pc := range paces(slices.DeleteFunc(runs, func(r ran) bool { return !r.at.After(known(r).RolledBackAt) })) {
			l := known(pc.of)
			if now, ok := l.Now(); ok {
				var was lease.Pace
				if json.Unmarshal(now.Data, &was) == nil && (!pc.pace.LastRun.After(was.RanLast(now)) ||
					math.Abs(was.Slowness-pc.pace.Slowness) < paceMoves && math.Abs(was.Failed-pc.pace.Failed) < paceMoves &&
						p.clock().Sub(now.At) < paceRefresh) {
					continue
				}
			}
			out = append(out, learned.New{Of: lease.PaceOf(pc.of.machine, pc.of.kind), Data: pc.pace, Runs: pc.runs, After: l.Last, RolledBackAt: l.RolledBackAt,
				Why: "against the same steps on other machines; a run a week older counts half"})
		}
	}); err != nil {
		return 0, fmt.Errorf("placement: read the values: %w", err)
	}
	if len(out) == 0 || ctx.Err() != nil {
		return 0, ctx.Err()
	}
	slices.SortFunc(out, func(a, b learned.New) int { return slices.Compare(a.Of, b.Of) })
	return p.values.Put(ctx, c, lease.PlacementLoop, out)
}

// paced is a machine's pace for a kind of step, both named by of, from runs
// runs.
type paced struct {
	of   ran
	pace lease.Pace
	runs int
}

// paces works out each machine's pace for each kind of step with MinRuns
// runs, of steps that ran on two machines or more: any other says nothing of
// a machine, only of the step. A machine whose time is known for none of them
// is as slow as usual.
func paces(runs []ran) []paced {
	type tally struct{ runs, failed int }
	type usual struct {
		tally
		seconds  []float64
		timed    map[string]bool // the machines that seconds are from
		machines map[string]tally
	}
	steps, newest := map[string]*usual{}, time.Time{}
	for _, r := range runs {
		u := steps[r.step]
		if u == nil {
			u = &usual{timed: map[string]bool{}, machines: map[string]tally{}}
			steps[r.step] = u
		}
		here := u.machines[r.machine]
		u.runs, here.runs = u.runs+1, here.runs+1
		if r.failed {
			u.failed, here.failed = u.failed+1, here.failed+1
		}
		u.machines[r.machine] = here
		if r.seconds > 0 {
			u.seconds, u.timed[r.machine] = append(u.seconds, r.seconds), true
		}
		if r.at.After(newest) {
			newest = r.at
		}
	}
	median := make(map[string]float64, len(steps))
	for s, u := range steps {
		if len(u.timed) > 1 {
			slices.Sort(u.seconds)
			median[s] = u.seconds[len(u.seconds)/2]
		}
	}
	type sums struct {
		paced
		weight, failed   float64
		timeWeight, slow float64
	}
	byMachine := map[[2]string]*sums{}
	for _, r := range runs {
		u := steps[r.step]
		if len(u.machines) < 2 {
			continue
		}
		k := [2]string{r.machine, r.kind}
		s := byMachine[k]
		if s == nil {
			s = &sums{paced: paced{of: ran{machine: r.machine, kind: r.kind}}}
			byMachine[k] = s
		}
		w := math.Exp2(-newest.Sub(r.at).Hours() / halfLife.Hours())
		s.runs++
		s.weight += w
		if m := median[r.step]; r.seconds > 0 && m > 0 {
			s.timeWeight += w
			// In doublings, so that half as long and twice as long weigh the same.
			s.slow += w * math.Log2(r.seconds/m)
		}
		here := u.machines[r.machine]
		s.failed -= w * float64(u.failed-here.failed) / float64(u.runs-here.runs)
		if r.failed {
			s.failed += w
		}
		if r.at.After(s.pace.LastRun) {
			s.pace.LastRun = r.at
		}
	}
	var out []paced
	for _, s := range byMachine {
		if s.runs < MinRuns {
			continue
		}
		s.pace.Slowness, s.pace.Failed = 1, round2(max(0, s.failed/s.weight))
		if s.timeWeight > 0 {
			s.pace.Slowness = round2(math.Exp2(s.slow / s.timeWeight))
		}
		out = append(out, s.paced)
	}
	return out
}

func round2(x float64) float64 { return math.Round(x*100) / 100 }
