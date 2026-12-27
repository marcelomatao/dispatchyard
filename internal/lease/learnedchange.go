package lease

import (
	"encoding/json"
	"math"
	"math/bits"
)

// ChangesLoop is the name of the learning loop whose values are how large a
// class of step's changes are: each a ChangeUsual, about what UsualOf says.
const ChangesLoop = "changes"

// UsualOf is what the learned size of s's class of changes is about: its
// repository, its kind and, for a model call that says what it is for, the
// class of task. So a class of task with the name of a kind stays apart from
// that kind.
func UsualOf(s Step) []string {
	if s.TaskClass != "" {
		return []string{s.Repo, s.Kind, s.TaskClass}
	}
	return []string{s.Repo, s.Kind}
}

// ChangeUsual is how many lines the changes of a class touched, added and
// removed, as their agents claimed: the median, the 95th percentile, and the
// lines for each step that succeeded, 0 when none did. It is a signal for
// people: it gives no step more room, and changes no level.
type ChangeUsual struct {
	Median      uint64 `json:"median"`
	P95         uint64 `json:"p95"`
	PerAccepted uint64 `json:"per_accepted"`
}

// Lines is how many lines c added and removed, if both are known, or the
// largest number where the two together are over it.
func (c Change) Lines() (uint64, bool) {
	if c.LinesAdded == nil || c.LinesRemoved == nil {
		return 0, false
	}
	n, over := bits.Add64(*c.LinesAdded, *c.LinesRemoved, 0)
	if over != 0 {
		return math.MaxUint64, true
	}
	return n, true
}

// overUsual returns the 95th percentile of l's class when change is far
// above what is usual for it, over both that and twice the median, and 0
// when it is not, or is not known.
func (v *View) overUsual(l Lease, change Change) uint64 {
	lines, ok := change.Lines()
	known, _ := v.learned.Of(ChangesLoop, UsualOf(l.Step)...)
	now, learnt := known.Now()
	var u ChangeUsual
	if !ok || !learnt || json.Unmarshal(now.Data, &u) != nil || u.P95 == 0 || lines <= u.P95 || lines/2 <= u.Median {
		return 0
	}
	return u.P95
}
