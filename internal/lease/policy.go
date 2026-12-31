package lease

import (
	"fmt"
	"math"
	"math/bits"
	"slices"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
)

// Policy is what admission decides by: the least room each kind of step
// is given, the bands of a machine's use, and how many leases may hold
// room at once.
type Policy struct {
	// Floors is the least room a step of each kind is given, until
	// a learned size replaces it. A step whose own estimate is larger is
	// given its estimate, so the estimate does set its cap and the room
	// it holds, up to EstimateTimes its floor. Every kind of step that
	// runs on a machine has a memory floor above zero.
	Floors map[string]Amounts
	// LearnedSizes are the kinds of step whose learned sizes are used in
	// place of their floors; every other kind keeps its floor.
	LearnedSizes []string
	// LearnedPlacement are the kinds of step that go to the machines where
	// steps of their kind ran fast and clean, among those with room; every
	// other kind goes where the most memory is left.
	LearnedPlacement []string
	// LearnedQuota holds back the model calls that their owner marked as
	// able to wait, for quota that its learned use says will go unused.
	LearnedQuota bool
	// Models chooses the model of a model call, by its class of task. A
	// call of any other class gets an account, and its agent chooses.
	Models map[string]ModelChoice
	// EstimateTimes is how many times its kind's floor a step's own
	// estimate of memory or disk may be; a larger estimate is refused. It
	// bounds what an agent can claim for itself.
	EstimateTimes int
	// EnterTight and LeaveTight are the bands of a machine's memory and
	// disk use, as fractions of their totals: a machine becomes tight when
	// either reaches EnterTight, and stops being tight only when both are
	// at or below LeaveTight, so a machine hovering at one line does not
	// flap.
	EnterTight, LeaveTight float64
	// PerAgent and PerCustomer are how many leases may hold room at once
	// for one agent and for one customer.
	PerAgent, PerCustomer int
	// QueuedPerAgent and QueuedPerCustomer are how many leases may wait
	// in the queue at once for one agent and for one customer; a request
	// that would queue past either is refused. The calls that LearnedQuota
	// may hold back are counted by themselves, up to as many again.
	QueuedPerAgent, QueuedPerCustomer int
	// Customers are the customers whose limits differ from the four above.
	Customers map[eventlog.CustomerID]Limits
	// Queues are the queues of other schedulers that steps go to in place of
	// a machine, by name.
	Queues map[string]Queue
	// OnlyMachine, when set, is the one machine that steps go to, whatever
	// others have reported: a computer's own, whose name may have changed.
	OnlyMachine string
	// StaleAfter is how old a machine's last report may be for admission
	// to grant on it: an older one may be from an agent that stopped.
	StaleAfter time.Duration
}

const gib = 1 << 30

// DefaultPolicy is the policy when no other is set: cautious floors, an
// estimate of at most 4 times its floor, a machine tight at 90% of its
// memory or disk used and eased at 80%, at most 4 leases holding room per
// agent and 32 per customer, at most 16 queued per agent and 256 per
// customer, and no grant on a machine that has not reported in 5 minutes.
func DefaultPolicy() Policy {
	return Policy{
		Floors: map[string]Amounts{
			"build":      {MemoryBytes: 4 * gib, DiskBytes: 10 * gib},
			"test":       {MemoryBytes: 4 * gib, DiskBytes: 5 * gib},
			"render":     {MemoryBytes: 8 * gib, DiskBytes: 20 * gib},
			"model_call": {},
		},
		EstimateTimes: 4,
		EnterTight:    0.90, LeaveTight: 0.80,
		PerAgent: 4, PerCustomer: 32,
		QueuedPerAgent: 16, QueuedPerCustomer: 256,
		StaleAfter: 5 * time.Minute,
	}
}

// Check reports what makes p unusable.
func (p Policy) Check() error {
	for _, kind := range kinds {
		f, ok := p.Floors[kind]
		if !ok {
			return fmt.Errorf("lease: the policy has no floor for %s steps", kind)
		}
		if kind != "model_call" && f.MemoryBytes == 0 {
			return fmt.Errorf("lease: the floor of %s steps has no memory; every step that runs on a machine "+
				"needs some", kind)
		}
	}
	for what, of := range map[string][]string{"sizes": p.LearnedSizes, "placement": p.LearnedPlacement} {
		for _, kind := range of {
			if kind == "model_call" || !slices.Contains(kinds, kind) {
				return fmt.Errorf("lease: learned %s for %q; want a kind of step that runs on a machine", what, kind)
			}
		}
	}
	for class, c := range p.Models {
		if err := c.check(class); err != nil {
			return err
		}
	}
	if p.EstimateTimes < 1 {
		return fmt.Errorf("lease: an estimate may be %d times its floor; want 1 or more", p.EstimateTimes)
	}
	if p.LeaveTight <= 0 || p.LeaveTight >= p.EnterTight || p.EnterTight > 1 {
		return fmt.Errorf("lease: the bands are %.2f to leave and %.2f to enter tight; want 0 < leave < enter <= 1",
			p.LeaveTight, p.EnterTight)
	}
	if err := p.limits("").check(); err != nil {
		return err
	}
	for c := range p.Customers {
		l := p.limits(c)
		if err := l.check(); err != nil {
			return fmt.Errorf("%w, for customer %s", err, c)
		}
	}
	for name, q := range p.Queues {
		if err := q.check(name); err != nil {
			return err
		}
	}
	if p.StaleAfter < time.Second {
		return fmt.Errorf("lease: a machine's report is stale after %s; want 1s or more", p.StaleAfter)
	}
	return nil
}

// checkEstimate refuses an estimate of a step of kind that claims more
// memory or disk than EstimateTimes its floor. A kind whose floor of one
// is zero, a model call's, is not bounded in it.
func (p Policy) checkEstimate(kind string, estimate Amounts) error {
	f := p.Floors[kind]
	times := uint64(max(p.EstimateTimes, 1)) //nolint:gosec // at least 1, so it fits
	if most := timesUpTo(f.MemoryBytes, times); f.MemoryBytes > 0 && estimate.MemoryBytes > most {
		return fmt.Errorf("%w: the estimate's memory, %d bytes, is over %d times the %s floor (%d bytes)",
			ErrInvalid, estimate.MemoryBytes, times, kind, most)
	}
	if most := timesUpTo(f.DiskBytes, times); f.DiskBytes > 0 && estimate.DiskBytes > most {
		return fmt.Errorf("%w: the estimate's disk, %d bytes, is over %d times the %s floor (%d bytes)",
			ErrInvalid, estimate.DiskBytes, times, kind, most)
	}
	return nil
}

// timesUpTo is a times b, or the largest uint64 where that would not fit.
func timesUpTo(a, b uint64) uint64 {
	if hi, lo := bits.Mul64(a, b); hi == 0 {
		return lo
	}
	return math.MaxUint64
}

// size is the room a step of kind is given: its floor, or the step's own
// estimate where that is larger, for each of memory and disk.
func (p Policy) size(kind string, estimate Amounts) Room {
	f := p.Floors[kind]
	return Room{MemoryBytes: max(f.MemoryBytes, estimate.MemoryBytes), DiskBytes: max(f.DiskBytes, estimate.DiskBytes)}
}

// tight reports whether a machine is tight after a report of used of
// total memory and disk, given whether it was tight before.
func (p Policy) tight(was bool, memUsed, memTotal, diskUsed, diskTotal uint64) bool {
	mem, disk := fraction(memUsed, memTotal), fraction(diskUsed, diskTotal)
	if was {
		return mem > p.LeaveTight || disk > p.LeaveTight
	}
	return mem >= p.EnterTight || disk >= p.EnterTight
}

// fraction is used of total, and none of nothing.
func fraction(used, total uint64) float64 {
	if total == 0 {
		return 0
	}
	return float64(used) / float64(total)
}
