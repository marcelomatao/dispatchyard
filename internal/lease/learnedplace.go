package lease

import (
	"encoding/json"
	"time"
)

// PlacementLoop is the name of the learning loop whose values are how well a
// machine runs a kind of step: each a Pace, about the machine and the kind.
const PlacementLoop = "placement"

// PaceOf is what a machine's learned pace for steps of kind is about.
func PaceOf(machine, kind string) []string { return []string{machine, kind} }

// Pace is how a machine ran steps that other machines ran too: Slowness is
// how long they took there in times their usual, 1 being usual, and Failed
// the share of them that failed there beyond their usual.
type Pace struct {
	Slowness float64 `json:"slowness"`
	Failed   float64 `json:"failed"`
}

// PaceLasts is how long a learned pace counts: a machine nobody measured
// since may have changed, and is taken as usual again, so it gets steps to
// be measured by.
const PaceLasts = 7 * 24 * time.Hour

// paceBand is how much worse than the best machine's cost one may be and
// still count as good as it: then the one with the most room is chosen.
const paceBand = 1.1

// cost is what a step takes under p in times its usual, counting that one
// that failed is run again.
func (p Pace) cost() float64 {
	return max(p.Slowness, 0.1) / (1 - min(max(p.Failed, 0), 0.9))
}

// paceCost is what steps of kind cost on machine at now, 1 when nothing
// recent is known or the policy does not go by it.
func (v *View) paceCost(machine, kind string, now time.Time) float64 {
	if !v.policy.UsesLearned(PlacementLoop, PaceOf(machine, kind)) {
		return 1
	}
	known, _ := v.learned.Of(PlacementLoop, PaceOf(machine, kind)...)
	last, ok := known.Now()
	var p Pace
	if !ok || !now.IsZero() && now.Sub(last.At) > PaceLasts || json.Unmarshal(last.Data, &p) != nil {
		return 1
	}
	return p.cost()
}
