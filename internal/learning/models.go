package learning

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/learned"
	"github.com/marcelomatao/dispatchyard/internal/lease"
)

const (
	// recentCalls is how many of a model's latest calls of a class count.
	recentCalls = 200
	// agentShare is one over the largest share that the outcomes of one
	// agent's calls have in what a class's models are judged by: the team's
	// own evaluation and everyone's outcomes.
	agentShare = 5
	// recordGrows is how much larger or smaller a record must be for a new
	// version, and recordMoves how far its share of failures must move.
	recordGrows = 1.1
	recordMoves = 0.05
)

// Models learns how the calls of each class of task went on each model that
// the broker chose for them.
type Models struct {
	leases *lease.Service
	values *learned.Service
	policy lease.Policy
}

// NewModels returns the loop on store. policy has the evaluation of each
// class's models.
func NewModels(store eventlog.Store, clock func() time.Time, policy lease.Policy) *Models {
	return &Models{leases: lease.NewService(store, lease.Options{Clock: clock}), values: learned.NewService(store, clock), policy: policy}
}

// Name is lease.ModelsLoop.
func (*Models) Name() string { return lease.ModelsLoop }

// call is how one call went, whose it was and whether it was of level C or D.
type call struct {
	at           time.Time
	agent        string
	high, failed bool
}

// ReadLog is Reader's.
func (m *Models) ReadLog(ctx context.Context, c eventlog.CustomerID) error {
	return readLog(ctx, c, m.leases, m.values)
}

// Learn is Loop's.
func (m *Models) Learn(ctx context.Context, c eventlog.CustomerID) (int, error) {
	classes := map[string]map[string][]call{} // by class, and by what a record is about
	if err := m.leases.Read(ctx, c, func(v *lease.View) {
		for _, l := range v.Leases() {
			if l.Model != "" && l.Outcome != "" {
				of, k := classes[l.Step.TaskClass], strings.Join(lease.RecordOf(l.Step.TaskClass, l.Account, l.Model), "\x00")
				if of == nil {
					of = map[string][]call{}
					classes[l.Step.TaskClass] = of
				}
				of[k] = append(of[k], call{at: l.EndedAt, agent: l.Agent, high: lease.HighLevel(l.Step.Level), failed: l.Outcome == lease.Failed})
			}
		}
	}); err != nil {
		return 0, fmt.Errorf("models: read the leases: %w", err)
	}
	var out []learned.New
	if err := m.values.Read(ctx, c, func(v *learned.View) {
		for _, class := range slices.Sorted(maps.Keys(classes)) {
			out = append(out, m.class(v, class, classes[class])...)
		}
	}); err != nil {
		return 0, fmt.Errorf("models: read the values: %w", err)
	}
	if len(out) == 0 || ctx.Err() != nil {
		return 0, ctx.Err()
	}
	return m.values.Put(ctx, c, lease.ModelsLoop, out)
}

// class is what changed in the records of class, from its calls by what their
// record is about.
func (m *Models) class(v *learned.View, class string, calls map[string][]call) (out []learned.New) {
	evaluated := 0.0
	for _, o := range m.policy.Models[class].Models {
		if !o.Unsafe {
			evaluated += o.Evaluated.Succeeded + o.Evaluated.Failed
		}
	}
	known := map[string]learned.Learned{}
	for k, cs := range calls {
		known[k], _ = v.Of(lease.ModelsLoop, strings.Split(k, "\x00")...)
		cs = slices.DeleteFunc(cs, func(c call) bool { return !c.at.After(known[k].RolledBackAt) })
		slices.SortStableFunc(cs, func(a, b call) int { return a.at.Compare(b.at) })
		calls[k] = cs
	}
	all, runs := records(calls, evaluated, func(call) bool { return true })
	high, _ := records(calls, evaluated, func(c call) bool { return c.high })
	for _, k := range slices.Sorted(maps.Keys(calls)) {
		r, was := lease.ModelRecord{Record: all[k], High: high[k]}, lease.ModelRecord{}
		if now, ok := known[k].Now(); ok && json.Unmarshal(now.Data, &was) != nil {
			was = lease.ModelRecord{}
		}
		if runs[k] == 0 || !newer(was.Record, r.Record) && !newer(was.High, r.High) {
			continue
		}
		out = append(out, learned.New{Of: strings.Split(k, "\x00"), Data: r, Runs: runs[k], After: known[k].Last, RolledBackAt: known[k].RolledBackAt,
			Why: fmt.Sprintf("how the last %d calls that said so went, with one agent's a fifth of what the class goes by at most", runs[k])})
	}
	return out
}

// records counts how the latest of a class's calls that count allows went, by
// what their record is about, and how many calls that is. calls are in order.
// Of a model's recentCalls, one agent's are at most one in agentShare. Then
// each agent's weigh less than 1 where that is what it takes to keep all of
// them, over the class, to one in agentShare of evaluated and every call.
func records(calls map[string][]call, evaluated float64, count func(call) bool) (rs map[string]lease.Record, runs map[string]int) {
	latest, each := map[string][]call{}, map[string]float64{}
	for k, cs := range calls {
		of := map[string]int{}
		for _, c := range slices.Backward(cs) {
			if len(latest[k]) == recentCalls {
				break
			}
			if !count(c) || of[c.agent] == recentCalls/agentShare {
				continue
			}
			of[c.agent]++
			each[c.agent]++
			latest[k] = append(latest[k], c)
		}
	}
	most := mostEach(slices.Collect(maps.Values(each)), evaluated)
	rs, runs = map[string]lease.Record{}, map[string]int{}
	for k, cs := range latest {
		var r lease.Record
		for _, c := range cs {
			if weight := min(1, most/each[c.agent]); c.failed {
				r.Failed += weight
			} else {
				r.Succeeded += weight
			}
		}
		rs[k], runs[k] = lease.Record{Succeeded: round2(r.Succeeded), Failed: round2(r.Failed)}, len(cs)
	}
	return rs, runs
}

// mostEach is the most that each agent's calls may weigh, each holding its
// number of them, for none to be over one in agentShare of what they weigh
// together with evaluated.
func mostEach(each []float64, evaluated float64) float64 {
	slices.SortFunc(each, func(a, b float64) int { return cmp.Compare(b, a) })
	rest := evaluated
	for _, n := range each {
		rest += n
	}
	// With the i largest at the most, and rest what all others weigh, the
	// most is one in agentShare of rest and i times itself.
	each = each[:min(len(each), agentShare-1)]
	for i, n := range each {
		if most := rest / float64(agentShare-i); n <= most {
			return most
		}
		rest -= n
	}
	return rest / float64(agentShare-len(each))
}

// newer reports whether r says enough else than was.
func newer(was, r lease.Record) bool {
	before, now := was.Succeeded+was.Failed, r.Succeeded+r.Failed
	if before == 0 || now == 0 {
		return before != now
	}
	return now >= before*recordGrows || now <= before/recordGrows || math.Abs(was.Failed/before-r.Failed/now) >= recordMoves
}
