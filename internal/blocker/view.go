package blocker

import (
	"cmp"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/agentsession"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/views"
)

// View is one customer's raised blockers, by their clear fields, and the
// agent sessions they are raised in, built from the log. It holds no text
// a blocker carries: what the checks need of that is read from the log and
// opened when needed. Make one with NewView. It is a views.View: it changes
// only by Apply.
type View struct {
	sessions *agentsession.View
	blockers map[string]raised
}

var _ views.View = (*View)(nil)

// raised is what the view keeps of one raised blocker: its clear fields
// and the seq of the event that holds the rest.
type raised struct {
	ID        string    `json:"id"`
	Agent     string    `json:"agent"`
	SessionID string    `json:"session_id"`
	Seq       uint64    `json:"seq"`
	RaisedAt  time.Time `json:"raised_at"`
	Deadline  time.Time `json:"deadline"` // zero when none was given
}

// NewView returns an empty view.
func NewView() *View {
	return &View{sessions: agentsession.NewView(), blockers: make(map[string]raised)}
}

// Apply changes the view by one event. A raised blocker it cannot read, or
// one raised twice, is an error: the log disagrees with itself. The agent
// sessions' events go to the sessions' own view, and any other event leaves
// the view as it was.
func (v *View) Apply(e eventlog.Event) error {
	if e.Type != RaisedType {
		return v.sessions.Apply(e)
	}
	if e.SchemaVersion != raisedVersion {
		return fmt.Errorf("%w: %s has data version %d; this build reads %d",
			ErrMalformed, e.Type, e.SchemaVersion, raisedVersion)
	}
	var cf clearFields
	if err := json.Unmarshal(e.Data, &cf); err != nil || cf.BlockerID == "" || cf.BlockerID != e.Subject {
		return fmt.Errorf("%w: event %d's data does not decode or names another blocker", ErrMalformed, e.Seq)
	}
	if _, ok := v.blockers[cf.BlockerID]; ok {
		return fmt.Errorf("blocker: %s raised twice", cf.BlockerID)
	}
	r := raised{
		ID: cf.BlockerID, Agent: cf.Agent, SessionID: cf.SessionID, Seq: e.Seq, RaisedAt: e.Time.UTC(),
	}
	if cf.Deadline != nil {
		r.Deadline = cf.Deadline.UTC()
	}
	v.blockers[r.ID] = r
	return nil
}

// Session returns the agent session with the given id.
func (v *View) Session(id string) (agentsession.Session, bool) { return v.sessions.Session(id) }

// candidates returns agent's blockers that a new blocker could repeat at
// now, as checks has it, oldest first.
func (v *View) candidates(agent string, now time.Time, checks Checks) []raised {
	var out []raised
	for _, r := range v.blockers {
		if r.Agent == agent && checks.open(Blocker{RaisedAt: r.RaisedAt, Deadline: r.Deadline}, now) {
			out = append(out, r)
		}
	}
	slices.SortFunc(out, func(a, b raised) int { return cmp.Compare(a.Seq, b.Seq) })
	return out
}

type viewSnapshot struct {
	Sessions json.RawMessage `json:"sessions"`
	Blockers []raised        `json:"blockers"`
}

// Snapshot returns the whole state.
func (v *View) Snapshot() ([]byte, error) {
	sessions, err := v.sessions.Snapshot()
	if err != nil {
		return nil, err
	}
	snap := viewSnapshot{Sessions: sessions, Blockers: make([]raised, 0, len(v.blockers))}
	for _, r := range v.blockers {
		snap.Blockers = append(snap.Blockers, r)
	}
	slices.SortFunc(snap.Blockers, func(a, b raised) int { return cmp.Compare(a.Seq, b.Seq) })
	return json.Marshal(snap)
}

// Restore replaces the state with one Snapshot returned.
func (v *View) Restore(b []byte) error {
	var snap viewSnapshot
	if err := json.Unmarshal(b, &snap); err != nil {
		return fmt.Errorf("blocker: restore: %w", err)
	}
	sessions := agentsession.NewView()
	if err := sessions.Restore(snap.Sessions); err != nil {
		return err
	}
	blockers := make(map[string]raised, len(snap.Blockers))
	for _, r := range snap.Blockers {
		if _, ok := blockers[r.ID]; ok {
			return fmt.Errorf("blocker: restore: %s is in the snapshot twice", r.ID)
		}
		blockers[r.ID] = r
	}
	v.sessions, v.blockers = sessions, blockers
	return nil
}
