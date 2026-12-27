package lease

import (
	"encoding/json"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/learned"
)

// PlacementLoop is the name of the learning loop whose values are how well a
// machine runs a kind of step: each a Pace, about the machine and the kind.
const PlacementLoop = "placement"

// PaceOf is what a machine's learned pace for steps of kind is about.
func PaceOf(machine, kind string) []string { return []string{machine, kind} }

// Pace is how a machine ran steps that other machines ran too: Slowness is
// how long the ones that did not fail took there in times their usual, 1
// being usual or not known, and Failed the share of them that failed there
// beyond the share that failed on the others. LastRun is when the last of
// them ended.
type Pace struct {
	Slowness float64   `json:"slowness"`
	Failed   float64   `json:"failed"`
	LastRun  time.Time `json:"last_run,omitzero"`
}

// RanLast is when the last run behind p ended: for a pace that does not say,
// when v, the version that holds it, was learned.
func (p Pace) RanLast(v learned.Value) time.Time {
	if p.LastRun.IsZero() {
		return v.At
	}
	return p.LastRun
}

// PaceLasts is how long a learned pace counts after the machine's last run: a
// machine nobody measured since may have changed, and is taken as usual
// again, so it gets steps to be measured by.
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
	if !ok || json.Unmarshal(last.Data, &p) != nil || !now.IsZero() && now.Sub(p.RanLast(last)) > PaceLasts {
		return 1
	}
	return p.cost()
}
