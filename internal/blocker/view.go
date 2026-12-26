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

// View is one customer's raised blockers, by their clear fields (the level
// included), whether each is answered, and the agent sessions they are raised in, built from
// the log. It holds no text
// a blocker carries: what the checks need of that is read from the log and
// opened when needed. Make one with NewView. It is a views.View: it changes
// only by Apply.
type View struct {
	sessions *agentsession.View
	blockers map[string]Status
}

var _ views.View = (*View)(nil)

// Status is what the view keeps of one raised blocker: its clear fields,
// the seq of the event that holds the rest, the seq of the event that
// records its answer as it stands, zero while it has none, and how many
// times a person has reversed one.
type Status struct {
	ID        string    `json:"id"`
	Agent     string    `json:"agent"`
	SessionID string    `json:"session_id"`
	Level     Level     `json:"level"`
	Seq       uint64    `json:"seq"`
	RaisedAt  time.Time `json:"raised_at"`
	Deadline  time.Time `json:"deadline"` // zero when none was given
	AnswerSeq uint64    `json:"answer_seq,omitempty"`
	Reversals int       `json:"reversals,omitempty"`
}

// NewView returns an empty view.
func NewView() *View {
	return &View{sessions: agentsession.NewView(), blockers: make(map[string]Status)}
}

// Apply changes the view by one event. A raised blocker it cannot read, or
// one raised twice, an answer to a blocker it does not hold or one answered
// already, and a reversal of an answer there is not, is an error: the log disagrees with itself. The agent
// sessions' events go to the sessions' own view, and any other event leaves
// the view as it was.
func (v *View) Apply(e eventlog.Event) error {
	switch e.Type {
	case RaisedType:
	case AnsweredType, ReversedType:
		return v.applyAnswer(e)
	default:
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
	level, err := ParseLevel(cf.Level)
	if err != nil {
		return fmt.Errorf("%w: event %d's level", ErrMalformed, e.Seq)
	}
	if _, ok := v.blockers[cf.BlockerID]; ok {
		return fmt.Errorf("blocker: %s raised twice", cf.BlockerID)
	}
	r := Status{
		ID: cf.BlockerID, Agent: cf.Agent, SessionID: cf.SessionID, Level: level, Seq: e.Seq,
		RaisedAt: e.Time.UTC(),
	}
	if cf.Deadline != nil {
		r.Deadline = cf.Deadline.UTC()
	}
	v.blockers[r.ID] = r
	return nil
}

// applyAnswer marks the blocker an answer event names as answered, by that
// event from now on.
func (v *View) applyAnswer(e eventlog.Event) error {
	if e.SchemaVersion != answeredVersion {
		return fmt.Errorf("%w: %s has data version %d; this build reads %d",
			ErrMalformed, e.Type, e.SchemaVersion, answeredVersion)
	}
	var d struct {
		BlockerID string `json:"blocker_id"`
	}
	if err := json.Unmarshal(e.Data, &d); err != nil || d.BlockerID == "" || d.BlockerID != e.Subject {
		return fmt.Errorf("%w: event %d's data does not decode or names another blocker", ErrMalformed, e.Seq)
	}
	r, ok := v.blockers[d.BlockerID]
	switch {
	case !ok:
		return fmt.Errorf("blocker: event %d answers %s, which was never raised", e.Seq, d.BlockerID)
	case e.Type == ReversedType && r.AnswerSeq == 0:
		return fmt.Errorf("blocker: event %d reverses the answer to %s, which has none", e.Seq, d.BlockerID)
	case e.Type == ReversedType:
		r.Reversals++
	case r.AnswerSeq != 0:
		return fmt.Errorf("blocker: %s answered twice, at seq %d and %d", d.BlockerID, r.AnswerSeq, e.Seq)
	}
	r.AnswerSeq = e.Seq
	v.blockers[r.ID] = r
	return nil
}

// Blocker returns what the view knows of the blocker with the given id.
func (v *View) Blocker(id string) (Status, bool) {
	r, ok := v.blockers[id]
	return r, ok
}

// Blockers returns every raised blocker, answered ones too, in the order
// they were raised.
func (v *View) Blockers() []Status {
	out := make([]Status, 0, len(v.blockers))
	for _, r := range v.blockers {
		out = append(out, r)
	}
	slices.SortFunc(out, func(a, b Status) int { return cmp.Compare(a.Seq, b.Seq) })
	return out
}

// Session returns the agent session with the given id.
func (v *View) Session(id string) (agentsession.Session, bool) { return v.sessions.Session(id) }

// candidates returns agent's blockers that a new blocker could repeat at
// now, as checks has it, oldest first: those not answered yet.
func (v *View) candidates(agent string, now time.Time, checks Checks) []Status {
	var out []Status
	for _, r := range v.blockers {
		if r.Agent == agent && r.AnswerSeq == 0 && checks.open(Blocker{RaisedAt: r.RaisedAt, Deadline: r.Deadline}, now) {
			out = append(out, r)
		}
	}
	slices.SortFunc(out, func(a, b Status) int { return cmp.Compare(a.Seq, b.Seq) })
	return out
}

type viewSnapshot struct {
	Sessions json.RawMessage `json:"sessions"`
	Blockers []Status        `json:"blockers"`
}

// Snapshot returns the whole state.
func (v *View) Snapshot() ([]byte, error) {
	sessions, err := v.sessions.Snapshot()
	if err != nil {
		return nil, err
	}
	return json.Marshal(viewSnapshot{Sessions: sessions, Blockers: v.Blockers()})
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
	blockers := make(map[string]Status, len(snap.Blockers))
	for _, r := range snap.Blockers {
		if _, ok := blockers[r.ID]; ok {
			return fmt.Errorf("blocker: restore: %s is in the snapshot twice", r.ID)
		}
		blockers[r.ID] = r
	}
	v.sessions, v.blockers = sessions, blockers
	return nil
}
