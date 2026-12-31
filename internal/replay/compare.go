package replay

import (
	"cmp"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/lease"
)

const gib = 1 << 30

// Sizes compares the memory that the steps of a kind would have been given.
type Sizes struct {
	Kind string
	// Runs is how many measured runs are compared, and Unknown how many are
	// left out: they hit the cap they ran with, and one of the sizes is
	// larger, so whether it would have been enough is not known.
	Runs, Unknown  int
	Fixed, Learned SizesSide
}

// SizesSide is one side of Sizes: how much memory it holds for a run, on
// average in GiB, and how many runs needed more than it gave.
type SizesSide struct {
	GiB  float64
	Over int
}

func (r *run) sizes(leases []lease.Lease) []Sizes {
	kinds := map[string]*Sizes{}
	for _, l := range leases {
		j, ok := r.judged[l.ID]
		if !ok || l.Machine == "" || l.Peak == nil || *l.Peak == 0 || l.Room.MemoryBytes == 0 {
			continue
		}
		k := at(kinds, l.Step.Kind)
		k.Kind = l.Step.Kind
		peak, fixed, learned := *l.Peak, j.fixed.Size.MemoryBytes, j.learned.Size.MemoryBytes
		if hit(peak, l.Room.MemoryBytes) && max(fixed, learned) > l.Room.MemoryBytes {
			k.Unknown++
			continue
		}
		k.Runs++
		for size, side := range map[*SizesSide]uint64{&k.Fixed: fixed, &k.Learned: learned} {
			size.GiB += float64(side) / gib
			if hit(peak, side) {
				size.Over++
			}
		}
	}
	out := byName(kinds)
	for i := range out {
		out[i].Fixed.GiB /= float64(max(out[i].Runs, 1))
		out[i].Learned.GiB /= float64(max(out[i].Runs, 1))
	}
	return out
}

// hit reports whether a step measured at peak reaches a cap: a step held at
// its cap is measured at it, or a little under.
func hit(peak, limit uint64) bool { return peak >= limit-limit/32 }

// Places compares the machines that the steps of a kind would have run on.
type Places struct {
	Kind           string
	Fixed, Learned PlacesSide
}

// PlacesSide is one side of Places: the runs that went to the machine it
// would have chosen, how long the Timed ones of them took in times what is
// usual for the same step, and the share that failed. Only steps that ran on
// two machines count, and time only from runs that did not fail and whose end
// the node agent or the runner saw, as in what is learned.
type PlacesSide struct {
	Runs, Timed      int
	Slowness, Failed float64
}

func (r *run) places(leases []lease.Lease) []Places {
	type step struct {
		seconds  []float64
		machines map[string]bool
	}
	steps := map[string]*step{}
	// The time is 0 for a run whose time does not count.
	key := func(l lease.Lease) (string, float64, bool) {
		if l.Machine == "" || l.EndedAt.IsZero() {
			return "", 0, false
		}
		k := strings.Join(lease.SizeOf(l.Step), "\x00")
		if l.Outcome == lease.Failed || !l.EndSeenAt.After(l.StartedAt) {
			return k, 0, true
		}
		return k, l.EndSeenAt.Sub(l.StartedAt).Seconds(), true
	}
	for _, l := range leases {
		if k, seconds, ok := key(l); ok {
			s := at(steps, k)
			if s.machines == nil {
				s.machines = map[string]bool{}
			}
			s.machines[l.Machine] = true
			if seconds > 0 {
				s.seconds = append(s.seconds, seconds)
			}
		}
	}
	for _, s := range steps {
		slices.Sort(s.seconds)
	}
	kinds := map[string]*Places{}
	for _, l := range leases {
		k, seconds, ok := key(l)
		j, known := r.judged[l.ID]
		if !ok || !known || len(steps[k].machines) < 2 {
			continue
		}
		p := at(kinds, l.Step.Kind)
		p.Kind = l.Step.Kind
		for side, chose := range map[*PlacesSide]string{&p.Fixed: j.fixed.Machine, &p.Learned: j.learned.Machine} {
			if chose != l.Machine {
				continue
			}
			side.Runs++
			if seconds > 0 {
				side.Timed++
				side.Slowness += math.Log2(seconds / steps[k].seconds[len(steps[k].seconds)/2])
			}
			if l.Outcome == lease.Failed {
				side.Failed++
			}
		}
	}
	out := byName(kinds)
	for i := range out {
		for _, side := range []*PlacesSide{&out[i].Fixed, &out[i].Learned} {
			if side.Timed > 0 {
				side.Slowness = math.Exp2(side.Slowness / float64(side.Timed))
			}
			if side.Runs > 0 {
				side.Failed /= float64(side.Runs)
			}
		}
	}
	return out
}

// Models compares the models that the calls of a class would have gone to.
type Models struct {
	Class          string
	Fixed, Learned ModelsSide
}

// ModelsSide is one side of Models: the calls that went to the model it
// would have chosen and said how they went, the share that succeeded, and
// what each success cost, which means nothing when none did.
type ModelsSide struct {
	Calls               int
	Succeeded, CostEach float64
}

func (r *run) models(leases []lease.Lease) []Models {
	classes := map[string]*Models{}
	for _, l := range leases {
		j, known := r.judged[l.ID]
		if !known || l.Model == "" || l.Outcome == "" {
			continue
		}
		cost := 0.0
		for _, m := range r.policy.Models[l.Step.TaskClass].Models {
			if m.Account == l.Account && m.Model == l.Model {
				cost = m.Cost
			}
		}
		if cost == 0 {
			continue // the policy no longer has this model
		}
		m := at(classes, l.Step.TaskClass)
		m.Class = l.Step.TaskClass
		for side, chose := range map[*ModelsSide]lease.Would{&m.Fixed: j.fixed, &m.Learned: j.learned} {
			if chose.Account != l.Account || chose.Model != l.Model {
				continue
			}
			side.Calls++
			side.CostEach += cost
			if l.Outcome == lease.Succeeded {
				side.Succeeded++
			}
		}
	}
	out := byName(classes)
	for i := range out {
		for _, side := range []*ModelsSide{&out[i].Fixed, &out[i].Learned} {
			if side.Succeeded == 0 {
				side.CostEach = 0
				continue
			}
			side.CostEach /= side.Succeeded
			side.Succeeded /= float64(side.Calls)
		}
	}
	return out
}

// Quota is how much of an account's quota went unused, and how well that was
// foreseen.
type Quota struct {
	Account, Quota string
	// Resets is how many times it reset, and Left the share of it left then,
	// on average.
	Resets int
	Left   float64
	// Forecasts is how many forecasts were made of that share, and Off how
	// far from it they were on average.
	Forecasts int
	Off       float64

	left, off float64 // sums
}

// Waits is how many model calls were marked as able to wait, and how many
// of them would have been held back when they were granted.
type Waits struct{ Calls, Held int }

func (r *run) waits(leases []lease.Lease) (w Waits) {
	for _, l := range leases {
		if j, ok := r.judged[l.ID]; ok && l.Step.CanWait && l.Step.Kind == "model_call" {
			w.Calls++
			if j.learned.Held {
				w.Held++
			}
		}
	}
	return w
}

// Changes says whether the size of a class's changes tells anything about
// its steps.
type Changes struct {
	Repo, Class string
	// Claimed is how many steps said how large their change was and how they
	// went; Marked how many of those were marked as far above usual.
	Claimed, Marked int
	// MarkedFailed and OthersFailed are the share of each that failed.
	MarkedFailed, OthersFailed float64
	// Memory is how the change before a step, made in the same session, goes
	// with the memory the step used against what is usual for it: 1 when the
	// larger change always comes with more, 0 when it tells nothing and -1
	// when it always comes with less. Pairs is how many steps it is from.
	Memory float64
	Pairs  int
}

func (r *run) changes(leases []lease.Lease) []Changes {
	classes, pairs := map[string]*Changes{}, map[string]*[][2]float64{}
	key := func(l lease.Lease) string { return strings.Join(lease.UsualOf(l.Step), "\x00") }
	leases = slices.Clone(leases)
	slices.SortStableFunc(leases, func(a, b lease.Lease) int { return a.RequestedAt.Compare(b.RequestedAt) })
	peaks := map[string][]float64{}
	for _, l := range leases {
		if l.Peak != nil && *l.Peak > 0 {
			k := strings.Join(lease.SizeOf(l.Step), "\x00")
			peaks[k] = append(peaks[k], float64(*l.Peak))
		}
	}
	for _, p := range peaks {
		slices.Sort(p)
	}
	type claim struct {
		at    time.Time
		lines uint64
	}
	last := map[string][]claim{} // by session, as they were released
	for _, l := range leases {
		if l.Change != nil {
			if lines, ok := l.Change.Lines(); ok {
				last[l.SessionID] = append(last[l.SessionID], claim{l.MovedAt, lines})
			}
		}
	}
	for _, l := range leases {
		c := Changes{Repo: l.Step.Repo, Class: strings.Join(lease.UsualOf(l.Step)[1:], " ")}
		if l.Change != nil && l.Outcome != "" {
			if _, ok := l.Change.Lines(); ok {
				m := at(classes, key(l))
				m.Repo, m.Class = c.Repo, c.Class
				m.Claimed++
				failed := 0.0
				if l.Outcome == lease.Failed {
					failed = 1
				}
				if r.marked[l.ID] {
					m.Marked++
					m.MarkedFailed += failed
				} else {
					m.OthersFailed += failed
				}
			}
		}
		if l.Peak == nil || *l.Peak == 0 {
			continue
		}
		var before *claim
		for _, cl := range last[l.SessionID] {
			if !cl.at.After(l.RequestedAt) && (before == nil || cl.at.After(before.at)) {
				before = &cl
			}
		}
		if before != nil {
			p := peaks[strings.Join(lease.SizeOf(l.Step), "\x00")]
			m := at(classes, key(l))
			m.Repo, m.Class = c.Repo, c.Class
			ps := at(pairs, key(l))
			*ps = append(*ps, [2]float64{float64(before.lines), float64(*l.Peak) / p[len(p)/2]})
		}
	}
	for k, c := range classes {
		if c.Marked > 0 {
			c.MarkedFailed /= float64(c.Marked)
		}
		if n := c.Claimed - c.Marked; n > 0 {
			c.OthersFailed /= float64(n)
		}
		if ps := pairs[k]; ps != nil {
			c.Pairs, c.Memory = len(*ps), goTogether(*ps)
		}
	}
	return byName(classes)
}

// goTogether is Spearman's rank correlation of the pairs, 0 when either side
// is all the same.
func goTogether(ps [][2]float64) float64 {
	n := float64(len(ps))
	var sum, a2, b2 float64
	a, b := ranks(ps, 0), ranks(ps, 1)
	for i := range ps {
		x, y := a[i]-(n-1)/2, b[i]-(n-1)/2
		sum, a2, b2 = sum+x*y, a2+x*x, b2+y*y
	}
	if a2 == 0 || b2 == 0 {
		return 0
	}
	return sum / math.Sqrt(a2*b2)
}

// ranks returns the rank of each pair's side, from 0, equal ones sharing
// the middle of theirs.
func ranks(ps [][2]float64, side int) []float64 {
	order := make([]int, len(ps))
	for i := range order {
		order[i] = i
	}
	slices.SortFunc(order, func(i, j int) int { return cmp.Compare(ps[i][side], ps[j][side]) })
	out := make([]float64, len(ps))
	for i := 0; i < len(order); {
		j := i
		for j < len(order) && ps[order[j]][side] == ps[order[i]][side] {
			j++
		}
		for _, o := range order[i:j] {
			out[o] = float64(i+j-1) / 2
		}
		i = j
	}
	return out
}
