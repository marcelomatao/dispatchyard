package lease

import (
	"cmp"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"math"
	"math/rand/v2"
	"regexp"
	"slices"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/resource"
)

// ModelsLoop is the name of the learning loop whose values are how a model
// did at a class of task: each a ModelRecord, about the class, the account and
// the model.
const ModelsLoop = "models"

// RecordOf is what the learned record of a model at a class is about.
func RecordOf(class, account, model string) []string { return []string{class, account, model} }

// Record is how many of a model's calls did what they were for, and how many
// did not.
type Record struct {
	Succeeded float64 `json:"succeeded"`
	Failed    float64 `json:"failed"`
}

// ModelRecord is how a model's calls of a class went: all of them, and, under
// High, those of level C and D alone.
type ModelRecord struct {
	Record
	High Record `json:"high,omitzero"`
}

// Of is the part of r that a choice for a call of level goes by.
func (r ModelRecord) Of(level string) Record {
	if HighLevel(level) {
		return r.High
	}
	return r.Record
}

// HighLevel reports whether level is C or D, whose calls learn only from one
// another.
func HighLevel(level string) bool { return level == "C" || level == "D" }

// ModelChoice is what the broker chooses the model of a class of task by:
// the models that may be chosen, with how each did in the team's own
// evaluation, which is what the choice starts from.
type ModelChoice struct {
	Models []ModelOption
	// Learn adds how the models' calls went to that evaluation, those of
	// level C and D alone for a call of level C or D. Without it
	// the choice goes by the evaluation alone, and never tries another model
	// than the best.
	Learn bool
	// Explore is the largest share of the class's calls that may go to
	// another model than the best, to learn how it does. Only calls of level
	// A or B ever do.
	Explore float64
}

// ModelOption is one model that may be chosen for a class of task.
type ModelOption struct {
	Account, Model string
	// Evaluated is how it did in the team's own evaluation.
	Evaluated Record
	// Cost is what a call costs, in any one unit for the whole class.
	Cost float64
	// Unsafe is a model that failed the evaluation's safety checks. It is
	// never chosen.
	Unsafe bool
}

const (
	// MaxExplore is the largest Explore a policy may have.
	MaxExplore = 0.2
	// asGood is how much less likely to succeed than the likeliest a model
	// may be and still be chosen for costing less.
	asGood = 0.05
	// exploreOver is how many of a class's last calls Explore is a share of.
	exploreOver = 100
)

var modelName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/@-]{0,127}$`)

// ValidModel reports whether name can be a model's name.
func ValidModel(name string) bool { return modelName.MatchString(name) }

// check reports what makes c unusable for class.
func (c ModelChoice) check(class string) error {
	if len(class) > maxTaskClass || !taskClass.MatchString(class) {
		return fmt.Errorf("lease: %q is no task class", class)
	}
	if math.IsNaN(c.Explore) || c.Explore < 0 || c.Explore > MaxExplore {
		return fmt.Errorf("lease: %s explores with %v of its calls; want 0 to %v", class, c.Explore, MaxExplore)
	}
	seen, safe := map[string]bool{}, false
	for _, m := range c.Models {
		k := m.Account + "\x00" + m.Model
		switch bad := func(x float64) bool { return math.IsNaN(x) || x < 0 || x > 1e12 }; {
		case m.Account == "" || !ValidModel(m.Model) || seen[k]:
			return fmt.Errorf("lease: %s's model %q of account %q is not named, or named twice", class, m.Model, m.Account)
		case bad(m.Evaluated.Succeeded) || bad(m.Evaluated.Failed) || bad(m.Cost) || m.Cost == 0:
			return fmt.Errorf("lease: %s's model %s needs its counts, and a cost above zero", class, m.Model)
		}
		seen[k], safe = true, safe || !m.Unsafe
	}
	if !safe {
		return fmt.Errorf("lease: %s has no model that may be chosen", class)
	}
	return nil
}

// mayUse reports whether account is that of a model that may be chosen.
func (c ModelChoice) mayUse(account string) bool {
	return slices.ContainsFunc(c.Models, func(m ModelOption) bool { return !m.Unsafe && m.Account == account })
}

// odds is one model that may be chosen now, with the record it is judged by.
type odds struct {
	ModelOption
	record Record
}

// admitModel picks the model, and with it the account, for call l of a class
// that the policy chooses models for. Among the models whose account has
// quota left, and is in spare unless that is nil, the best is the one with the least cost for each success, of
// those about as likely to succeed as any. A call that may explore draws how
// likely each is from what is known of it (Thompson sampling), so a model
// that little is known of is tried now and then. The draw comes from the
// lease's id: the same lease always gets the same one.
func (v *View) admitModel(l Lease, c ModelChoice, spare map[string]float64, now time.Time) decision {
	var may []odds
	for _, m := range c.Models {
		if _, ok := spare[m.Account]; m.Unsafe || spare != nil && !ok || !v.quotaLeft(m.Account, now) {
			continue
		}
		o := odds{ModelOption: m, record: m.Evaluated}
		if c.Learn {
			known, _ := v.learned.Of(ModelsLoop, RecordOf(l.Step.TaskClass, m.Account, m.Model)...)
			var r ModelRecord
			if last, ok := known.Now(); ok && json.Unmarshal(last.Data, &r) == nil {
				o.record.Succeeded += max(r.Of(l.Step.Level).Succeeded, 0)
				o.record.Failed += max(r.Of(l.Step.Level).Failed, 0)
			}
		}
		may = append(may, o)
	}
	if len(may) == 0 {
		return decision{reason: "no account of the models for " + l.Step.TaskClass + " has quota left"}
	}
	best := pickModel(may, func(o odds) float64 { return (o.record.Succeeded + 1) / (o.record.Succeeded + o.record.Failed + 2) })
	pick := best
	if c.Learn && (l.Step.Level == "A" || l.Step.Level == "B") && v.mayExplore(l.Step.TaskClass, c.Explore) {
		h := fnv.New64a()
		_, _ = h.Write([]byte(l.ID))
		rng := rand.New(rand.NewPCG(h.Sum64(), 0)) //nolint:gosec // a repeatable draw, not a secret
		pick = pickModel(may, func(o odds) float64 { return beta(rng, o.record.Succeeded+1, o.record.Failed+1) })
	}
	return decision{account: pick.Account, model: pick.Model, explored: pick.Account != best.Account || pick.Model != best.Model}
}

// pickModel is the one of may with the least cost for each success, among
// those whose likelihood of it is within asGood of the largest.
func pickModel(may []odds, likely func(odds) float64) odds {
	type scored struct {
		odds
		p float64
	}
	all, top := make([]scored, len(may)), 0.0
	for i, o := range may {
		all[i] = scored{o, likely(o)}
		top = max(top, all[i].p)
	}
	all = slices.DeleteFunc(all, func(s scored) bool { return s.p < top-asGood })
	return slices.MinFunc(all, func(a, b scored) int { return cmp.Compare(a.Cost/a.p, b.Cost/b.p) }).odds
}

// mayExplore reports whether one more call of class to another model than
// the best stays within share of its last calls.
func (v *View) mayExplore(class string, share float64) bool {
	last, explored := v.explored[class], 1
	for _, e := range last {
		if e {
			explored++
		}
	}
	return float64(explored) <= share*float64(len(last)+1)
}

// noteExplored keeps whether the last call of class that the broker chose
// the model of was explored, with those of the ones before it that
// mayExplore counts.
func (v *View) noteExplored(class string, explored bool) {
	last := append(v.explored[class], explored)
	v.explored[class] = last[max(0, len(last)-(exploreOver-1)):]
}

// quotaLeft reports whether the account called name was reported, is not for
// the broker's own calls alone, and has every quota left at now.
func (v *View) quotaLeft(name string, now time.Time) bool {
	for _, a := range v.resources.Accounts() {
		if a.Name == name {
			return !a.BrokerOnly && !slices.ContainsFunc(a.Quotas, func(q resource.Quota) bool { return q.Room() == 0 && (now.IsZero() || now.Before(q.ResetsAt)) })
		}
	}
	return false
}

// beta draws from the beta distribution of a and b, both at least 1.
func beta(rng *rand.Rand, a, b float64) float64 {
	x, y := gamma(rng, a), gamma(rng, b)
	return x / (x + y)
}

// gamma draws from the gamma distribution of shape k, at least 1, and scale
// 1, by Marsaglia and Tsang's method.
func gamma(rng *rand.Rand, k float64) float64 {
	d := k - 1.0/3
	c := 1 / math.Sqrt(9*d)
	for {
		x := rng.NormFloat64()
		v := 1 + c*x
		if v <= 0 {
			continue
		}
		v = v * v * v
		if math.Log(1-rng.Float64()) < 0.5*x*x+d-d*v+d*math.Log(v) {
			return d * v
		}
	}
}
