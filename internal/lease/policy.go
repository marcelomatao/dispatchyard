package lease

import "fmt"

// Policy is what admission decides by: the least room each kind of step
// is given, the bands of a machine's use, and how many leases may hold
// room at once.
type Policy struct {
	// Floors is the least room a step of each kind is given, until
	// learned sizes replace them. A step whose own estimate is larger is
	// given its estimate; the estimate never sets a cap.
	Floors map[string]Amounts
	// EnterTight and LeaveTight are the bands of a machine's memory and
	// disk use, as fractions of their totals: a machine becomes tight when
	// either reaches EnterTight, and stops being tight only when both are
	// at or below LeaveTight, so a machine hovering at one line does not
	// flap.
	EnterTight, LeaveTight float64
	// PerAgent and PerCustomer are how many leases may hold room at once
	// for one agent and for one customer.
	PerAgent, PerCustomer int
}

const gib = 1 << 30

// DefaultPolicy is the policy when no other is set: cautious floors, a
// machine tight at 90% of its memory or disk used and eased at 80%, and
// at most 4 leases holding room per agent and 32 per customer.
func DefaultPolicy() Policy {
	return Policy{
		Floors: map[string]Amounts{
			"build":      {MemoryBytes: 4 * gib, DiskBytes: 10 * gib},
			"test":       {MemoryBytes: 4 * gib, DiskBytes: 5 * gib},
			"render":     {MemoryBytes: 8 * gib, DiskBytes: 20 * gib},
			"model_call": {},
		},
		EnterTight: 0.90, LeaveTight: 0.80,
		PerAgent: 4, PerCustomer: 32,
	}
}

// Check reports what makes p unusable.
func (p Policy) Check() error {
	for _, kind := range kinds {
		if _, ok := p.Floors[kind]; !ok {
			return fmt.Errorf("lease: the policy has no floor for %s steps", kind)
		}
	}
	if p.LeaveTight <= 0 || p.LeaveTight >= p.EnterTight || p.EnterTight > 1 {
		return fmt.Errorf("lease: the bands are %.2f to leave and %.2f to enter tight; want 0 < leave < enter <= 1",
			p.LeaveTight, p.EnterTight)
	}
	if p.PerAgent < 1 || p.PerCustomer < p.PerAgent {
		return fmt.Errorf("lease: %d leases per agent and %d per customer; want 1 or more, and no fewer per customer",
			p.PerAgent, p.PerCustomer)
	}
	return nil
}

// size is the room a step of kind is given: its floor, or the step's own
// estimate where that is larger, for each of memory and disk.
func (p Policy) size(kind string, estimate Amounts) Amounts {
	s := p.Floors[kind]
	s.MemoryBytes = max(s.MemoryBytes, estimate.MemoryBytes)
	s.DiskBytes = max(s.DiskBytes, estimate.DiskBytes)
	return s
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
