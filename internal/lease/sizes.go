package lease

import (
	"cmp"
	"slices"
)

// ChangeSize is how large the changes agents claimed for one kind of step
// were, per commit.
type ChangeSize struct {
	Kind string
	// Releases and Commits count the releases whose claim gave commits and
	// lines, and their commits; the others are not counted.
	Releases, Commits uint64
	// Mean and Median are lines (added and removed) per commit, the median
	// over commits, each taking its release's lines per commit.
	Mean, Median float64
}

// ChangeSizes returns the change size of each kind of step with any
// counted release that the view holds, by kind. A claim that leaves out the commits or either
// count of lines, or gives no commits, is not counted: unknown is never
// taken as zero.
func (v *View) ChangeSizes() []ChangeSize {
	type release struct {
		commits   uint64
		perCommit float64
	}
	byKind := make(map[string][]release)
	for _, l := range v.leases {
		c := l.Change
		if c == nil || c.Commits == nil || *c.Commits == 0 || c.LinesAdded == nil || c.LinesRemoved == nil {
			continue
		}
		lines := float64(*c.LinesAdded) + float64(*c.LinesRemoved)
		byKind[l.Step.Kind] = append(byKind[l.Step.Kind], release{*c.Commits, lines / float64(*c.Commits)})
	}
	out := make([]ChangeSize, 0, len(byKind))
	for kind, rs := range byKind {
		slices.SortFunc(rs, func(a, b release) int { return cmp.Compare(a.perCommit, b.perCommit) })
		s := ChangeSize{Kind: kind, Releases: uint64(len(rs))}
		var lines float64
		for _, r := range rs {
			s.Commits += r.commits
			lines += r.perCommit * float64(r.commits)
		}
		s.Mean = lines / float64(s.Commits)
		s.Median = weightedMedian(rs, s.Commits, func(r release) (uint64, float64) { return r.commits, r.perCommit })
		out = append(out, s)
	}
	slices.SortFunc(out, func(a, b ChangeSize) int { return cmp.Compare(a.Kind, b.Kind) })
	return out
}

// weightedMedian returns the median of sorted items, each counted weight
// times, of total weight: with an even total, the mean of the middle two.
func weightedMedian[T any](items []T, total uint64, of func(T) (uint64, float64)) float64 {
	lo, hi := (total-1)/2, total/2
	var seen uint64
	var a, b float64
	for _, it := range items {
		w, x := of(it)
		if seen <= lo && lo < seen+w {
			a = x
		}
		if seen <= hi && hi < seen+w {
			b = x
		}
		seen += w
	}
	return (a + b) / 2
}
