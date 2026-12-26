package lease

import (
	"encoding/json"
	"slices"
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
