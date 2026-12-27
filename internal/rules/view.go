package rules

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/blocker/answer"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/sealing"
	"github.com/marcelomatao/dispatchyard/internal/views"
)

// ReversalsToDrop is how many answers of one version of a rule people
// reverse before it answers nothing more.
const ReversalsToDrop = 2

// View is one customer's rules: in force, waiting to be confirmed, dropped
// or ended, built from the log. What each says stays sealed in it. Make one with
// NewView. It is a views.View: it changes only by Apply.
type View struct {
	byID map[string]entry
	// changed is the seq of the last event about a rule.
	changed uint64
	// removed are the records whose text was removed for good, blockers and
	// rules, destroyed is whether all of the customer's was, and textRemoved
	// is the seq of the last removal of a rule's.
	removed     map[string]bool
	destroyed   bool
	textRemoved uint64
}

var _ views.View = (*View)(nil)

// entry is one rule as the view and its snapshot keep it. At least one of
// InForce, Waiting and Dropped is set, and never both InForce and Dropped,
// or else Ended is.
type entry struct {
	ID string `json:"id"`
	// Seq is where the rule was first proposed, which orders the rules.
	Seq uint64 `json:"seq"`
	// Last is the newest version there has been.
	Last    int      `json:"last"`
	InForce *version `json:"in_force,omitempty"`
	Waiting *version `json:"waiting,omitempty"`
	// Before was in force until the last one was confirmed in its place. A
	// person can put it back.
	Before *version `json:"before,omitempty"`
	// Dropped was in force until ReversalsToDrop of its answers were
	// reversed. It stays, so that people see why the rule stopped, until
	// another version is confirmed or the rule is removed.
	Dropped *version `json:"dropped,omitempty"`
	// Ended is what a rule that was removed, or never confirmed, said. It
	// is kept so that the broker does not propose again, from the same
	// answers, what a person has decided against.
	Ended *version `json:"ended,omitempty"`
	// Since is the seq of the last event that decided against it: a
	// rejection, a removal, a rollback or the reversal that dropped it.
	Since uint64 `json:"since,omitempty"`
}

// version is one version of a rule.
type version struct {
	N           int       `json:"n"`
	Sealed      []byte    `json:"sealed"`
	ProposedBy  string    `json:"proposed_by,omitempty"` // empty for the broker
	ProposedAt  time.Time `json:"proposed_at"`
	ConfirmedBy string    `json:"confirmed_by,omitempty"`
	ConfirmedAt time.Time `json:"confirmed_at,omitzero"`
	// Reversed is how many of its answers people have reversed.
	Reversed int `json:"reversed,omitempty"`
	// Answers are the blockers whose answers the broker proposed it from.
	Answers []string `json:"answers,omitempty"`
}

// NewView returns an empty view.
func NewView() *View {
	return &View{byID: make(map[string]entry), removed: make(map[string]bool)}
}

// Apply changes the view by one event. An event that does not fit the rule
// as it stands is ErrMalformed: the log disagrees with itself. Any other
// type of event leaves the view as it was.
func (v *View) Apply(e eventlog.Event) error {
	switch e.Type {
	case ProposedType, ConfirmedType, RejectedType, RemovedType, RolledBackType:
	case answer.ReversedType:
		return v.reversed(e)
	case sealing.RecordRemovedType:
		id, err := sealing.RemovedRecord(e)
		if err != nil {
			return malformedf(e, "%v", err)
		}
		if _, ok := v.byID[id]; ok {
			v.textRemoved = e.Seq
		}
		v.removed[id] = true
		return nil
	case sealing.KeyDestroyedType:
		v.destroyed = true
		return nil
	default:
		return nil
	}
	d, by, err := readEvent(e)
	if err != nil {
		return err
	}
	v.changed = e.Seq
	r, known := v.byID[d.ID]
	if e.Type == ProposedType {
		if d.Version != r.Last+1 {
			return malformedf(e, "version %d after %d", d.Version, r.Last)
		}
		if !known {
			r = entry{ID: d.ID, Seq: e.Seq}
		}
		r.Last = d.Version
		r.Waiting = &version{N: d.Version, Sealed: d.Sealed, ProposedBy: by, ProposedAt: e.Time.UTC(), Answers: d.Answers}
		r.Ended = nil
		v.byID[d.ID] = r
		return nil
	}
	if !known || r.Ended != nil {
		return malformedf(e, "there is no rule %s", d.ID)
	}
	if e.Type == RolledBackType {
		if r.Before == nil || r.Before.N != d.Version {
			return malformedf(e, "version %d of %s was not in force before", d.Version, d.ID)
		}
		x := *r.Before
		x.ConfirmedBy, x.ConfirmedAt, x.Reversed = by, e.Time.UTC(), 0
		r.InForce, r.Before, r.Dropped, r.Since = &x, nil, nil, e.Seq
		v.byID[d.ID] = r
		return nil
	}
	if e.Type != RemovedType && (r.Waiting == nil || r.Waiting.N != d.Version) {
		return malformedf(e, "version %d of %s does not wait", d.Version, d.ID)
	}
	switch e.Type {
	case ConfirmedType:
		w := *r.Waiting
		w.ConfirmedBy, w.ConfirmedAt = by, e.Time.UTC()
		if r.InForce != nil {
			r.Before = r.InForce
		}
		r.InForce, r.Waiting, r.Dropped = &w, nil, nil
	case RejectedType:
		r.end(e.Seq, r.Waiting)
		r.Waiting = nil
	case RemovedType:
		r.end(e.Seq, r.InForce, r.Dropped, r.Waiting)
		r.InForce, r.Waiting, r.Dropped, r.Before = nil, nil, nil, nil
	}
	if r.live() {
		r.Ended = nil
	}
	v.byID[d.ID] = r
	return nil
}

// reversed counts a person's reversal against the rule version whose answer
// it replaces, and drops that version at ReversalsToDrop. A reversal of
// anyone else's answer, or of a version no longer in force, changes nothing.
func (v *View) reversed(e eventlog.Event) error {
	was, err := answer.ReversedOf(e)
	if err != nil {
		return malformedf(e, "%v", err)
	}
	id, n, ok := ofAnswerer(was)
	r := v.byID[id]
	if !ok || r.InForce == nil || r.InForce.N != n {
		return nil
	}
	x := *r.InForce
	x.Reversed++
	r.InForce = &x
	if x.Reversed >= ReversalsToDrop {
		r.InForce, r.Dropped, r.Since = nil, &x, e.Seq
	}
	v.byID[id], v.changed = r, e.Seq
	return nil
}

// end keeps the first of versions there is as what r said, decided against
// at seq.
func (r *entry) end(seq uint64, versions ...*version) {
	r.Since = seq
	for _, x := range versions {
		if x != nil {
			r.Ended = x
			return
		}
	}
}

// live reports whether r is more than a rule that ended.
func (r entry) live() bool { return r.InForce != nil || r.Waiting != nil || r.Dropped != nil }

// entries returns the rules in the order they were first proposed.
func (v *View) entries() []entry {
	return slices.SortedFunc(maps.Values(v.byID), func(a, b entry) int { return cmp.Compare(a.Seq, b.Seq) })
}

type viewSnapshot struct {
	Rules       []entry  `json:"rules"`
	Changed     uint64   `json:"changed"`
	Removed     []string `json:"removed,omitempty"`
	Destroyed   bool     `json:"destroyed,omitempty"`
	TextRemoved uint64   `json:"text_removed,omitempty"`
}

// Snapshot returns the whole state.
func (v *View) Snapshot() ([]byte, error) {
	return json.Marshal(viewSnapshot{Rules: v.entries(), Changed: v.changed,
		Removed: slices.Sorted(maps.Keys(v.removed)), Destroyed: v.destroyed, TextRemoved: v.textRemoved})
}

// Restore replaces the state with one Snapshot returned.
func (v *View) Restore(b []byte) error {
	var snap viewSnapshot
	if err := json.Unmarshal(b, &snap); err != nil {
		return fmt.Errorf("rules: restore: %w", err)
	}
	byID := make(map[string]entry, len(snap.Rules))
	for _, r := range snap.Rules {
		if _, ok := byID[r.ID]; ok || r.live() == (r.Ended != nil) {
			return fmt.Errorf("rules: restore: %s is in the snapshot twice, or neither live nor ended", r.ID)
		}
		byID[r.ID] = r
	}
	removed := make(map[string]bool, len(snap.Removed))
	for _, id := range snap.Removed {
		removed[id] = true
	}
	*v = View{byID: byID, changed: snap.Changed, removed: removed, destroyed: snap.Destroyed, textRemoved: snap.TextRemoved}
	return nil
}
