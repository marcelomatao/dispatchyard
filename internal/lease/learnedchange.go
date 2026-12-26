package lease

import "encoding/json"

// ChangesLoop is the name of the learning loop whose values are how large a
// class of step's changes are: each a ChangeUsual, about a repository and
// the class.
const ChangesLoop = "changes"

// ClassOf is s's class of task: what its agent says a model call is for, or
// else its kind.
func ClassOf(s Step) string {
	if s.TaskClass != "" {
		return s.TaskClass
	}
	return s.Kind
}

// UsualOf is what the learned size of s's class of changes is about.
func UsualOf(s Step) []string { return []string{s.Repo, ClassOf(s)} }

// ChangeUsual is how many lines the changes of a class touched, added and
// removed, as their agents claimed: the median, the 95th percentile, and the
// lines for each step that succeeded, 0 when none did. It is a signal for
// people: it gives no step more room, and changes no level.
type ChangeUsual struct {
	Median      uint64 `json:"median"`
	P95         uint64 `json:"p95"`
	PerAccepted uint64 `json:"per_accepted"`
}

// Lines is how many lines c added and removed, if both are known.
func (c Change) Lines() (uint64, bool) {
	if c.LinesAdded == nil || c.LinesRemoved == nil {
		return 0, false
	}
	n := *c.LinesAdded + *c.LinesRemoved
	return max(n, *c.LinesAdded), true // a sum past the largest number stays large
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
