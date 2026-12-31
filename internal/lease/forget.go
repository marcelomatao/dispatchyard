package lease

import (
	"cmp"
	"slices"
	"strconv"
	"strings"
)

// A view keeps every lease that is not released, and of the released ones the
// latest: so that a broker's memory, and what a step waits for its lease, do
// not grow with the age of the log. The log keeps them all. What is kept
// follows from the log alone, so every view of it keeps the same.
const (
	// keptLatest released leases are kept whatever their step: what comes
	// after a release, such as an outcome, is of one of these.
	keptLatest = 2000
	// keptPerStep are kept of each step on each machine or model, however
	// long ago: what the broker learns looks at no more. Those that say how
	// their run went are counted apart from those that do not, so that a
	// lease released with no word of its run takes no other's place.
	keptPerStep = 200
	// keptMost is the most kept in all, the oldest of them given up first.
	keptMost = 10000
	// keptSlack is how many releases past what is kept are let come before
	// the view looks for what to forget again.
	keptSlack = 1000
)

// stepKey names what l's run says something about: its step, where it ran, and
// whether its peak or its outcome is known.
func stepKey(l *Lease) string {
	said := strconv.FormatBool(l.Peak != nil || l.Outcome != "")
	return strings.Join(append(SizeOf(l.Step), l.Step.TaskClass, l.Machine, l.Account, l.Model, said), "\x00")
}

// hold adds l, a lease that is not released.
func (v *View) hold(l *Lease) { v.leases[l.ID], v.open[l.ID] = l, l }

// released notes that l was, and forgets what the view need not keep once
// enough were.
func (v *View) released(l *Lease) {
	delete(v.open, l.ID)
	if v.fresh++; v.keepAll || v.fresh < keptSlack || len(v.leases)-len(v.open) <= keptLatest {
		return
	}
	v.fresh = 0
	ended := make([]*Lease, 0, len(v.leases)-len(v.open))
	for id, l := range v.leases {
		if _, ok := v.open[id]; !ok {
			ended = append(ended, l)
		}
	}
	slices.SortFunc(ended, func(a, b *Lease) int { return cmp.Or(b.MovedAt.Compare(a.MovedAt), cmp.Compare(a.ID, b.ID)) })
	of := make(map[string]int)
	for i, l := range ended {
		k := stepKey(l)
		of[k]++
		// A key that was not revoked yet still has to be.
		if owed := l.KeyID != "" && !l.KeyRevoked; owed || i < keptLatest || of[k] <= keptPerStep && i < keptMost {
			continue
		}
		delete(v.leases, l.ID)
		v.forgotten++
	}
}

// Forgotten returns how many released leases the view no longer holds.
func (v *View) Forgotten() int { return v.forgotten }

// some returns the leases of from that keep holds, by when they were
// requested.
func some(from map[string]*Lease, keep func(*Lease) bool) []Lease {
	var out []Lease
	for _, l := range from {
		if keep(l) {
			out = append(out, *l)
		}
	}
	slices.SortFunc(out, func(a, b Lease) int {
		return cmp.Or(a.RequestedAt.Compare(b.RequestedAt), cmp.Compare(a.ID, b.ID))
	})
	return out
}
