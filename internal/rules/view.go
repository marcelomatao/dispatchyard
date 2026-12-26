package rules

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/views"
)

// View is one customer's rules that are in force or wait to be confirmed,
// built from the log. What each says stays sealed in it. Make one with
// NewView. It is a views.View: it changes only by Apply.
type View struct {
	byID map[string]entry
	// changed is the seq of the last event about a rule.
	changed uint64
}

var _ views.View = (*View)(nil)

// entry is one rule as the view and its snapshot keep it. At least one of
// InForce and Waiting is set.
type entry struct {
	ID string `json:"id"`
	// Seq is where the rule was first proposed, which orders the rules.
	Seq uint64 `json:"seq"`
	// Last is the newest version there has been.
	Last    int      `json:"last"`
	InForce *version `json:"in_force,omitempty"`
	Waiting *version `json:"waiting,omitempty"`
}

// version is one version of a rule.
type version struct {
	N           int       `json:"n"`
	Sealed      []byte    `json:"sealed"`
	ProposedBy  string    `json:"proposed_by"`
	ProposedAt  time.Time `json:"proposed_at"`
	ConfirmedBy string    `json:"confirmed_by,omitempty"`
	ConfirmedAt time.Time `json:"confirmed_at,omitzero"`
}

// NewView returns an empty view.
func NewView() *View { return &View{byID: make(map[string]entry)} }

// Apply changes the view by one event. An event that does not fit the rule
// as it stands is ErrMalformed: the log disagrees with itself. Any other
// type of event leaves the view as it was.
func (v *View) Apply(e eventlog.Event) error {
	switch e.Type {
	case ProposedType, ConfirmedType, RejectedType, RemovedType:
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
		r.Waiting = &version{N: d.Version, Sealed: d.Sealed, ProposedBy: by, ProposedAt: e.Time.UTC()}
		v.byID[d.ID] = r
		return nil
	}
	if !known {
		return malformedf(e, "there is no rule %s", d.ID)
	}
	if e.Type != RemovedType && (r.Waiting == nil || r.Waiting.N != d.Version) {
		return malformedf(e, "version %d of %s does not wait", d.Version, d.ID)
	}
	switch e.Type {
	case ConfirmedType:
		w := *r.Waiting
		w.ConfirmedBy, w.ConfirmedAt = by, e.Time.UTC()
		r.InForce, r.Waiting = &w, nil
	case RejectedType:
		r.Waiting = nil
	case RemovedType:
		r.InForce, r.Waiting = nil, nil
	}
	if r.InForce == nil && r.Waiting == nil {
		delete(v.byID, d.ID)
		return nil
	}
	v.byID[d.ID] = r
	return nil
}

// entries returns the rules in the order they were first proposed.
func (v *View) entries() []entry {
	return slices.SortedFunc(maps.Values(v.byID), func(a, b entry) int { return cmp.Compare(a.Seq, b.Seq) })
}

type viewSnapshot struct {
	Rules   []entry `json:"rules"`
	Changed uint64  `json:"changed"`
}

// Snapshot returns the whole state.
func (v *View) Snapshot() ([]byte, error) {
	return json.Marshal(viewSnapshot{Rules: v.entries(), Changed: v.changed})
}

// Restore replaces the state with one Snapshot returned.
func (v *View) Restore(b []byte) error {
	var snap viewSnapshot
	if err := json.Unmarshal(b, &snap); err != nil {
		return fmt.Errorf("rules: restore: %w", err)
	}
	byID := make(map[string]entry, len(snap.Rules))
	for _, r := range snap.Rules {
		if _, ok := byID[r.ID]; ok || r.InForce == nil && r.Waiting == nil {
			return fmt.Errorf("rules: restore: %s is in the snapshot twice or has no version", r.ID)
		}
		byID[r.ID] = r
	}
	v.byID, v.changed = byID, snap.Changed
	return nil
}
