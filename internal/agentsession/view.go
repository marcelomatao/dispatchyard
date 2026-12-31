package agentsession

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/views"
)

// Session is one agent session as the log tells it.
type Session struct {
	ID    string `json:"id"`
	Agent string `json:"agent"`
	Owner string `json:"owner"`
	// Label is the agent's name for the session, and Doing what it last
	// said it was doing; either may be empty.
	Label string `json:"label"`
	Doing string `json:"doing"`
	// HeartbeatEvery is how often the agent was asked to call heartbeat.
	HeartbeatEvery time.Duration `json:"heartbeat_every"`
	RegisteredAt   time.Time     `json:"registered_at"`
	// LastSeen is the time of the registration or of the last heartbeat.
	LastSeen time.Time `json:"last_seen"`
	// StaleAt is when the session goes stale unless a heartbeat comes first.
	StaleAt time.Time `json:"stale_at"`
	// Stale is set when the broker marked the session stale, at
	// MarkedStaleAt, and cleared by the next heartbeat.
	Stale         bool      `json:"stale"`
	MarkedStaleAt time.Time `json:"marked_stale_at"`
}

// AgentSummary is one agent and how many of its sessions are live and
// stale.
type AgentSummary struct {
	Name, Owner string
	Live, Stale int
}

// A view keeps every session that is not stale, and of the stale ones those
// marked in the last keptFor and the keptLatest marked last: agents come and
// go, and a broker's memory must not grow with the age of the log. An agent
// that comes back after that registers again.
const (
	keptFor    = time.Hour
	keptLatest = 1000
	// keptSlack is how many sessions go stale between two looks for what
	// to forget.
	keptSlack = 500
)

// View is one customer's agent sessions, built from the log. Make one with
// NewView. It is a views.View: it changes only by Apply.
type View struct {
	sessions map[string]*Session
	// fresh is how many went stale since the view last forgot any, and
	// forgotten how many it did not keep.
	fresh, forgotten int
}

var _ views.View = (*View)(nil)

// NewView returns an empty view.
func NewView() *View { return &View{sessions: make(map[string]*Session)} }

// Apply changes the view by one event. Events of other kinds leave it as it
// was. An event of its own that it cannot read, or that names a session it
// does not hold, or registers one twice, is an error: the log disagrees with
// itself. Once it has forgotten sessions, what is said of one that it does not
// hold is left out instead.
func (v *View) Apply(e eventlog.Event) error {
	switch e.Type {
	case TypeRegistered:
		var d registeredData
		if err := decode(e, &d); err != nil {
			return err
		}
		if _, ok := v.sessions[d.SessionID]; ok {
			return fmt.Errorf("agentsession: session %q registered twice", d.SessionID)
		}
		v.sessions[d.SessionID] = &Session{
			ID: d.SessionID, Agent: d.Agent, Owner: d.Owner, Label: d.Label,
			HeartbeatEvery: time.Duration(d.HeartbeatSeconds) * time.Second,
			RegisteredAt:   e.Time, LastSeen: e.Time, StaleAt: d.StaleAt,
		}
	case TypeHeartbeat:
		var d heartbeatData
		s, err := v.own(e, &d, &d.SessionID)
		if err != nil || s == nil {
			return err
		}
		s.LastSeen, s.StaleAt = e.Time, d.StaleAt
		s.Stale, s.MarkedStaleAt = false, time.Time{}
		if d.Doing != "" {
			s.Doing = d.Doing
		}
	case TypeStale:
		var d staleData
		s, err := v.own(e, &d, &d.SessionID)
		if err != nil || s == nil {
			return err
		}
		s.Stale, s.MarkedStaleAt = true, e.Time
		if v.fresh++; v.fresh >= keptSlack {
			v.forget(e.Time)
		}
	}
	return nil
}

// forget gives up the sessions the view need not keep at now, the time of the
// event it applies: every view of one log keeps the same.
func (v *View) forget(now time.Time) {
	v.fresh = 0
	var stale []*Session
	for _, s := range v.sessions {
		if s.Stale {
			stale = append(stale, s)
		}
	}
	slices.SortFunc(stale, func(a, b *Session) int {
		return cmp.Or(b.MarkedStaleAt.Compare(a.MarkedStaleAt), cmp.Compare(a.ID, b.ID))
	})
	for _, s := range stale[min(keptLatest, len(stale)):] {
		if now.Sub(s.MarkedStaleAt) > keptFor {
			delete(v.sessions, s.ID)
			v.forgotten++
		}
	}
}

// Forgotten returns how many stale sessions the view no longer holds.
func (v *View) Forgotten() int { return v.forgotten }

// own decodes e's data into d and returns the session its id names, or nil
// when it may be one the view has forgotten.
func (v *View) own(e eventlog.Event, d any, id *string) (*Session, error) {
	if err := decode(e, d); err != nil {
		return nil, err
	}
	s, ok := v.sessions[*id]
	if !ok && v.forgotten > 0 {
		return nil, nil
	}
	if !ok {
		return nil, fmt.Errorf("agentsession: %s names session %q, which was never registered", e.Type, *id)
	}
	return s, nil
}

// decode reads e's data into d, strictly.
func decode(e eventlog.Event, d any) error {
	if e.SchemaVersion != schemaVersion {
		return fmt.Errorf("agentsession: %s has data schema version %d; this build reads %d",
			e.Type, e.SchemaVersion, schemaVersion)
	}
	dec := json.NewDecoder(bytes.NewReader(e.Data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(d); err != nil {
		return fmt.Errorf("agentsession: read %s data: %w", e.Type, err)
	}
	return nil
}

// Session returns the session with the given id.
func (v *View) Session(id string) (Session, bool) {
	s, ok := v.sessions[id]
	if !ok {
		return Session{}, false
	}
	return *s, true
}

// Sessions returns every session the view holds, stale ones included, by agent
// name, then by when they registered.
func (v *View) Sessions() []Session {
	out := make([]Session, 0, len(v.sessions))
	for _, s := range v.sessions {
		out = append(out, *s)
	}
	slices.SortFunc(out, func(a, b Session) int {
		return cmp.Or(cmp.Compare(a.Agent, b.Agent), a.RegisteredAt.Compare(b.RegisteredAt),
			cmp.Compare(a.ID, b.ID))
	})
	return out
}

// Agents returns every agent that has a session, by name, with how many of
// its sessions are live and how many stale.
func (v *View) Agents() []AgentSummary {
	var out []AgentSummary
	for _, s := range v.Sessions() {
		if len(out) == 0 || out[len(out)-1].Name != s.Agent {
			out = append(out, AgentSummary{Name: s.Agent, Owner: s.Owner})
		}
		if s.Stale {
			out[len(out)-1].Stale++
		} else {
			out[len(out)-1].Live++
		}
	}
	return out
}

// Due returns the sessions not yet marked stale whose deadline is at or
// before now.
func (v *View) Due(now time.Time) []Session {
	var out []Session
	for _, s := range v.Sessions() {
		if !s.Stale && !now.Before(s.StaleAt) {
			out = append(out, s)
		}
	}
	return out
}

type snapshot struct {
	Sessions  []Session `json:"sessions"`
	Fresh     int       `json:"fresh,omitempty"`
	Forgotten int       `json:"forgotten,omitempty"`
}

// Snapshot returns the whole state.
func (v *View) Snapshot() ([]byte, error) {
	return json.Marshal(snapshot{Sessions: v.Sessions(), Fresh: v.fresh, Forgotten: v.forgotten})
}

// Restore replaces the state with one Snapshot returned.
func (v *View) Restore(b []byte) error {
	var snap snapshot
	if err := json.Unmarshal(b, &snap); err != nil {
		return fmt.Errorf("agentsession: restore: %w", err)
	}
	sessions := make(map[string]*Session, len(snap.Sessions))
	for _, s := range snap.Sessions {
		if _, ok := sessions[s.ID]; ok {
			return errors.New("agentsession: restore: a session is in the snapshot twice")
		}
		sessions[s.ID] = &s
	}
	v.sessions, v.fresh, v.forgotten = sessions, snap.Fresh, snap.Forgotten
	return nil
}
