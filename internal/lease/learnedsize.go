package lease

import (
	"encoding/json"
	"math"
	"slices"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/resource"
)

// SizesLoop is the name of the learning loop whose values are step sizes:
// each a Room, about a step's kind, repository and command.
const SizesLoop = "sizes"

// SizeOf is what a learned size of s is about.
func SizeOf(s Step) []string { return []string{s.Kind, s.Repo, s.Command} }

// Bounds are the least and the most memory and disk a learned size of a
// step of kind may give it: an eighth of the kind's floor in memory and the
// whole of it in disk, and as much as an agent's own estimate may ask for.
// Memory is measured by the node agent; disk is what agents say they used,
// so it can only raise what the floor gives.
func (p Policy) Bounds(kind string) (least, most Room) {
	f, times := p.Floors[kind], uint64(max(p.EstimateTimes, 1)) //nolint:gosec // at least 1, so it fits
	return Room{MemoryBytes: f.MemoryBytes / 8, DiskBytes: f.DiskBytes},
		Room{MemoryBytes: timesUpTo(f.MemoryBytes, times), DiskBytes: timesUpTo(f.DiskBytes, times)}
}

// Within is r held to p's Bounds for steps of kind.
func (p Policy) Within(kind string, r Room) Room {
	least, most := p.Bounds(kind)
	return Room{MemoryBytes: min(max(r.MemoryBytes, least.MemoryBytes), most.MemoryBytes),
		DiskBytes: min(max(r.DiskBytes, least.DiskBytes), most.DiskBytes)}
}

// UsesLearned reports whether p uses what the learning loop called loop
// learned of a thing.
func (p Policy) UsesLearned(loop string, of []string) bool {
	switch loop {
	case SizesLoop: // of a kind, a repository and a command
		return len(of) == 3 && slices.Contains(p.LearnedSizes, of[0])
	case PlacementLoop: // of a machine and a kind
		return len(of) == 2 && slices.Contains(p.LearnedPlacement, of[1])
	case ModelsLoop: // of a class, an account and a model
		return len(of) == 3 && p.Models[of[0]].Learn
	}
	return loop == ChangesLoop || loop == QuotaLoop && p.LearnedQuota
}

// size is the room lease l's step is given: its learned size where the
// policy uses those of its kind and there is one, else its kind's floor, or
// the step's own estimate where that is larger.
func (v *View) size(l Lease) Room {
	fixed := v.policy.size(l.Step.Kind, l.Estimate)
	if !v.policy.UsesLearned(SizesLoop, SizeOf(l.Step)) {
		return fixed
	}
	known, _ := v.learned.Of(SizesLoop, SizeOf(l.Step)...)
	now, ok := known.Now()
	var r Room
	if !ok || json.Unmarshal(now.Data, &r) != nil {
		return fixed
	}
	r = v.policy.Within(l.Step.Kind, r)
	return Room{MemoryBytes: max(r.MemoryBytes, l.Estimate.MemoryBytes), DiskBytes: max(r.DiskBytes, l.Estimate.DiskBytes)}
}

// sizeFor is the room admission looks for on the machines for l's step at
// now: its size, or, when that is a learned one that no reporting machine
// could take even with nothing on it, the kind's floor or the step's
// estimate, as with nothing learned.
func (v *View) sizeFor(l Lease, now time.Time) Room {
	r, reporting := v.size(l), 0
	for _, m := range v.resources.Machines() {
		if v.stale(m, now) {
			continue
		}
		if reporting++; v.policy.takes(m, r) {
			return r
		}
	}
	if reporting == 0 {
		return r
	}
	return v.policy.size(l.Step.Kind, l.Estimate)
}

// takes reports whether machine m, with nothing on it, has room for r below
// the tight line.
func (p Policy) takes(m resource.MachineRoom, r Room) bool {
	return r.MemoryBytes <= m.Memory.Total && fraction(r.MemoryBytes, m.Memory.Total) < p.EnterTight &&
		r.DiskBytes <= m.Disk.Total && fraction(r.DiskBytes, m.Disk.Total) < p.EnterTight
}

// MostForAStep is the most memory and the most disk that a step could be
// given on one of the customer's machines with no other step's memory in use
// there, going by each one's last report: up to the line where a tight
// machine is eased, so it still fits when the machine itself uses a little
// more. With no machine there is no limit.
func (v *View) MostForAStep() Room {
	machines := v.resources.Machines()
	if len(machines) == 0 {
		return Room{MemoryBytes: math.MaxUint64, DiskBytes: math.MaxUint64}
	}
	var most Room
	for _, m := range machines {
		mem := m.Memory.Free
		for _, s := range m.Steps {
			mem += min(s.MemoryBytes, m.Memory.Total-mem)
		}
		most.MemoryBytes = max(most.MemoryBytes, v.policy.eased(mem, m.Memory.Total))
		most.DiskBytes = max(most.DiskBytes, v.policy.eased(m.Disk.Free, m.Disk.Total))
	}
	return most
}

// eased is how much of free, of total, can be used and leave no more in use
// than LeaveTight.
func (p Policy) eased(free, total uint64) uint64 {
	return free - min(free, uint64((1-p.LeaveTight)*float64(total)))
}
