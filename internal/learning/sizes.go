package learning

import (
	"cmp"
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
	// MinRuns is how many measured runs of a step it takes to learn its
	// size; until then its kind's floor applies, unless a run hits its cap.
	MinRuns = 10
	// recentRuns is how many of the latest runs count.
	recentRuns = 50
	// recentHits is how many runs after one that hit its cap the raise it
	// caused stays, whatever the others needed.
	recentHits = MinRuns
	// hitTimes is what a step that hit its cap is taken to need, in caps:
	// how much more it would have used is not known.
	hitTimes = 1.5
	// unit is what sizes are rounded up to.
	unit = 64 << 20
)

// Sizes learns how much memory and disk each step needs, by its kind,
// repository and command: a high percentile of its recent runs plus a
// margin that shrinks as runs pile up. A run that hit its cap raises the
// size at once.
type Sizes struct {
	leases *lease.Service
	values *learned.Service
	policy lease.Policy
}

// NewSizes returns the loop on store. policy bounds the sizes; one with no
// floors is lease.DefaultPolicy.
func NewSizes(store eventlog.Store, clock func() time.Time, policy lease.Policy) *Sizes {
	if len(policy.Floors) == 0 {
		policy = lease.DefaultPolicy()
	}
	return &Sizes{leases: lease.NewService(store, lease.Options{Clock: clock, Policy: policy}),
		values: learned.NewService(store, clock), policy: policy}
}

// Name is lease.SizesLoop.
func (*Sizes) Name() string { return lease.SizesLoop }

var _ Reader = (*Sizes)(nil)

// ReadLog is Reader's.
func (s *Sizes) ReadLog(ctx context.Context, c eventlog.CustomerID) error {
	if err := s.leases.Read(ctx, c, func(*lease.View) {}); err != nil {
		return fmt.Errorf("sizes: read the leases: %w", err)
	}
	if err := s.values.Read(ctx, c, func(*learned.View) {}); err != nil {
		return fmt.Errorf("sizes: read the values: %w", err)
	}
	return nil
}

// run is what one run of a step used.
type run struct {
	agent        string
	granted, at  time.Time
	memory, disk uint64
	hit          bool
	// caches is whether memory may count file caches, which fill whatever
	// room a step has: then it is more than the step needs, by nobody knows
	// how much.
	caches bool
}

// Learn is Loop's.
func (s *Sizes) Learn(ctx context.Context, c eventlog.CustomerID) (int, error) {
	runs := map[string][]run{} // by the step, as sizeKey has it
	var most lease.Room
	if err := s.leases.Read(ctx, c, func(v *lease.View) {
		most = v.MostForAStep()
		for _, l := range v.Leases() {
			if r, ok := runOf(l); ok {
				k := strings.Join(lease.SizeOf(l.Step), "\x00")
				runs[k] = append(runs[k], r)
			}
		}
	}); err != nil {
		return 0, fmt.Errorf("sizes: read the leases: %w", err)
	}
	var out []learned.New
	if err := s.values.Read(ctx, c, func(v *learned.View) {
		for k, rs := range runs {
			of := strings.Split(k, "\x00")
			known, _ := v.Of(lease.SizesLoop, of...)
			if n, ok := s.next(of, known, rs, most); ok {
				out = append(out, n)
			}
		}
	}); err != nil {
		return 0, fmt.Errorf("sizes: read the values: %w", err)
	}
	if len(out) == 0 || ctx.Err() != nil {
		return 0, ctx.Err()
	}
	slices.SortFunc(out, func(a, b learned.New) int { return slices.Compare(a.Of, b.Of) })
	return s.values.Put(ctx, c, lease.SizesLoop, out)
}

// runOf is what lease l's step used, once its node agent or its runner
// measured it: a run that nobody measured teaches nothing. Nor does one that
// failed, which may have ended before it used what it needs, unless it hit its
// cap first.
func runOf(l lease.Lease) (run, bool) {
	if l.State != lease.Released || l.Machine == "" || l.Peak == nil || *l.Peak == 0 || l.Room.MemoryBytes == 0 {
		return run{}, false
	}
	r := run{agent: l.Agent, granted: l.GrantedAt, at: l.MovedAt,
		memory: *l.Peak, disk: l.Used.DiskBytes, caches: !l.PeakWithoutCaches}
	// A step held at its cap is measured a little under it: the caches that
	// the kernel has not taken back yet are left out. One measured with its
	// caches may be at its cap for them alone.
	if !r.caches && r.memory >= l.Room.MemoryBytes-l.Room.MemoryBytes/16 {
		r.hit, r.memory = true, uint64(hitTimes*float64(l.Room.MemoryBytes))
	}
	return r, r.hit || l.Outcome != lease.Failed
}

// next is the size to put in force from rs, a step's runs, given what is
// known of it, if it is to change. No size is raised above most, what
// the customer's machines could give the step now. A run granted before the
// last rollback had a size that an admin has since taken back, so it does
// not count.
func (s *Sizes) next(of []string, known learned.Learned, rs []run, most lease.Room) (learned.New, bool) {
	rs = slices.DeleteFunc(slices.Clone(rs), func(r run) bool { return !r.granted.After(known.RolledBackAt) })
	slices.SortStableFunc(rs, func(a, b run) int { return a.at.Compare(b.at) })
	rs = rs[max(0, len(rs)-recentRuns):]
	raised, hits, caches := uint64(0), 0, 0
	for i, r := range rs {
		if r.caches {
			caches++
		}
		if r.hit {
			hits++
			if i >= len(rs)-recentHits {
				raised = max(raised, r.memory)
			}
		}
	}
	if len(rs) < MinRuns && raised == 0 {
		return learned.New{}, false
	}
	is, inForce := s.inForce(of[0], known)
	// Fewer runs than MinRuns only raise the memory that is in force.
	size := is
	why := fmt.Sprintf("a run hit its cap; %d of the last %d runs did", hits, len(rs))
	if len(rs) >= MinRuns {
		margin := 1.1 + 1/math.Sqrt(float64(len(rs)))
		size.MemoryBytes = p95(rs, func(r run) uint64 {
			need := uint64(margin * float64(r.memory))
			if r.caches {
				return min(need, s.policy.Floors[of[0]].MemoryBytes)
			}
			return need
		})
		size.DiskBytes = uint64(margin * float64(p95(rs, func(r run) uint64 { return r.disk })))
		if raised <= size.MemoryBytes {
			why = fmt.Sprintf("the 95th percentile of the last %d runs, plus %.0f%%", len(rs), (margin-1)*100)
			if caches > 0 {
				why += fmt.Sprintf("; %d of them counted with their file caches, to the floor at most", caches)
			}
		}
	}
	most = s.policy.Within(of[0], lease.Room{MemoryBytes: most.MemoryBytes / unit * unit, DiskBytes: most.DiskBytes / unit * unit})
	most = lease.Room{MemoryBytes: max(most.MemoryBytes, is.MemoryBytes), DiskBytes: max(most.DiskBytes, is.DiskBytes)}
	raised = min(raised, most.MemoryBytes)
	if len(rs) < MinRuns && raised <= is.MemoryBytes {
		return learned.New{}, false
	}
	size.MemoryBytes = min(roundUp(max(size.MemoryBytes, raised)), most.MemoryBytes)
	size.DiskBytes = min(roundUp(size.DiskBytes), most.DiskBytes)
	size = s.policy.Within(of[0], size)
	if floor := s.policy.Floors[of[0]].MemoryBytes; size.MemoryBytes < floor && oneAgent(rs) {
		size.MemoryBytes = floor
		why = fmt.Sprintf("the floor, since one agent alone made the last %d runs", len(rs))
	}
	if inForce && near(is.MemoryBytes, size.MemoryBytes) && near(is.DiskBytes, size.DiskBytes) && raised <= is.MemoryBytes {
		return learned.New{}, false
	}
	return learned.New{Of: of, Data: size, Runs: len(rs), Why: why, After: known.Last, RolledBackAt: known.RolledBackAt}, true
}

// oneAgent reports whether a single agent made all of rs. What one agent
// runs under a step's name says little of what it takes others.
func oneAgent(rs []run) bool {
	return !slices.ContainsFunc(rs, func(r run) bool { return r.agent != rs[0].agent })
}

// inForce is the size of steps of kind now: the learned one that known has,
// if any, else the kind's floor.
func (s *Sizes) inForce(kind string, known learned.Learned) (size lease.Room, isLearned bool) {
	if now, ok := known.Now(); ok && json.Unmarshal(now.Data, &size) == nil {
		return size, true
	}
	f := s.policy.Floors[kind]
	return lease.Room{MemoryBytes: f.MemoryBytes, DiskBytes: f.DiskBytes}, false
}

// p95 is the 95th percentile of what of says of rs, by the nearest rank.
func p95(rs []run, of func(run) uint64) uint64 {
	all := make([]uint64, len(rs))
	for i, r := range rs {
		all[i] = of(r)
	}
	slices.SortFunc(all, cmp.Compare)
	return all[int(math.Ceil(0.95*float64(len(all))))-1]
}

func roundUp(n uint64) uint64 { return (n + unit - 1) / unit * unit }

// near reports whether b is within a tenth of a: too little to be worth a
// new version.
func near(a, b uint64) bool {
	return math.Abs(float64(a)-float64(b)) <= float64(a)/10
}
