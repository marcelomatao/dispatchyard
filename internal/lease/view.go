package lease

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/agentsession"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/views"
)

// Lease is one lease as the log tells it.
type Lease struct {
	ID        string  `json:"id"`
	SessionID string  `json:"session_id"`
	Agent     string  `json:"agent"`
	Owner     string  `json:"owner"`
	Step      Step    `json:"step"`
	Estimate  Amounts `json:"estimate"`
	State     State   `json:"state"`
	// Reason is why it waits, was taken back or was released.
	Reason string `json:"reason"`
	// Machine or Account is what the grant holds; LapsesAt is when the
	// grant lapses unless the step starts.
	Machine  string    `json:"machine"`
	Account  string    `json:"account"`
	LapsesAt time.Time `json:"lapses_at"`
	// Used is what the step used, as given at release.
	Used        Amounts   `json:"used"`
	RequestedAt time.Time `json:"requested_at"`
	// MovedAt is when it last moved.
	MovedAt time.Time `json:"moved_at"`
}

// View is one customer's leases, built from the log, and the agents'
// sessions they are for. Make one with NewView. It is a views.View: it
// changes only by Apply.
type View struct {
	leases   map[string]*Lease
	sessions *agentsession.View
}

var _ views.View = (*View)(nil)

// NewView returns an empty view.
func NewView() *View {
	return &View{leases: make(map[string]*Lease), sessions: agentsession.NewView()}
}

// Apply changes the view by one event. The agent sessions' events go to
// the sessions' own view, and other kinds leave it as it was. An event of
// its own that it cannot read, that names a lease it does not hold, or
// that moves a lease in a way a lease cannot move, is an error: the log
// disagrees with itself.
func (v *View) Apply(e eventlog.Event) error {
	switch e.Type {
	default:
		return v.sessions.Apply(e)
	case TypeRequested:
		var d requestedData
		if err := decode(e, &d); err != nil {
			return err
		}
		if _, ok := v.leases[d.LeaseID]; ok {
			return fmt.Errorf("lease: lease %q requested twice", d.LeaseID)
		}
		v.leases[d.LeaseID] = &Lease{
			ID: d.LeaseID, SessionID: d.SessionID, Agent: d.Agent, Owner: d.Owner, Step: d.Step,
			Estimate: d.Estimate, State: Requested, RequestedAt: e.Time, MovedAt: e.Time,
		}
	case TypeQueued:
		var d reasonData
		l, err := v.move(e, &d, &d.LeaseID, Queued)
		if err != nil {
			return err
		}
		l.Reason = d.Reason
	case TypeGranted:
		var d grantedData
		l, err := v.move(e, &d, &d.LeaseID, Granted)
		if err != nil {
			return err
		}
		if (d.Machine == "") == (d.Account == "") {
			return fmt.Errorf("lease: the grant of lease %q holds %q and %q, want one of a machine or an account",
				d.LeaseID, d.Machine, d.Account)
		}
		l.Machine, l.Account, l.LapsesAt, l.Reason = d.Machine, d.Account, d.LapsesAt, ""
	case TypeStarted:
		var d startedData
		if _, err := v.move(e, &d, &d.LeaseID, Running); err != nil {
			return err
		}
	case TypeReleased:
		var d releasedData
		l, err := v.move(e, &d, &d.LeaseID, Released)
		if err != nil {
			return err
		}
		if d.Reason != ReasonReleased && d.Reason != ReasonLapsed {
			return fmt.Errorf("lease: lease %q released for %q, which is no reason", d.LeaseID, d.Reason)
		}
		l.Reason, l.Used = d.Reason, d.Used
	case TypeTakenBack:
		var d reasonData
		l, err := v.move(e, &d, &d.LeaseID, TakenBack)
		if err != nil {
			return err
		}
		l.Reason = d.Reason
	}
	return nil
}

// move decodes e's data into d and moves the lease its id names to to.
func (v *View) move(e eventlog.Event, d any, id *string, to State) (*Lease, error) {
	if err := decode(e, d); err != nil {
		return nil, err
	}
	l, ok := v.leases[*id]
	if !ok {
		return nil, fmt.Errorf("lease: %s names lease %q, which was never requested", e.Type, *id)
	}
	if !l.State.CanMoveTo(to) {
		return nil, fmt.Errorf("lease: %s moves lease %q from %s to %s, which a lease cannot", e.Type, *id, l.State, to)
	}
	l.State, l.MovedAt = to, e.Time
	return l, nil
}

// decode reads e's data into d, strictly.
func decode(e eventlog.Event, d any) error {
	if e.SchemaVersion != schemaVersion {
		return fmt.Errorf("lease: %s has data schema version %d; this build reads %d",
			e.Type, e.SchemaVersion, schemaVersion)
	}
	dec := json.NewDecoder(bytes.NewReader(e.Data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(d); err != nil {
		return fmt.Errorf("lease: read %s data: %w", e.Type, err)
	}
	return nil
}

// Lease returns the lease with the given id.
func (v *View) Lease(id string) (Lease, bool) {
	l, ok := v.leases[id]
	if !ok {
		return Lease{}, false
	}
	return *l, true
}

// Leases returns every lease, released ones too, by when it was requested.
func (v *View) Leases() []Lease {
	out := make([]Lease, 0, len(v.leases))
	for _, l := range v.leases {
		out = append(out, *l)
	}
	slices.SortFunc(out, func(a, b Lease) int {
		return cmp.Or(a.RequestedAt.Compare(b.RequestedAt), cmp.Compare(a.ID, b.ID))
	})
	return out
}

// Lapsed returns the granted leases whose grant lapsed by now unstarted.
func (v *View) Lapsed(now time.Time) []Lease {
	var out []Lease
	for _, l := range v.Leases() {
		if l.State == Granted && !now.Before(l.LapsesAt) {
			out = append(out, l)
		}
	}
	return out
}

// Session returns the agent session with the given id.
func (v *View) Session(id string) (agentsession.Session, bool) { return v.sessions.Session(id) }

type snapshot struct {
	Sessions json.RawMessage `json:"sessions"`
	Leases   []Lease         `json:"leases"`
}

// Snapshot returns the whole state.
func (v *View) Snapshot() ([]byte, error) {
	sessions, err := v.sessions.Snapshot()
	if err != nil {
		return nil, err
	}
	return json.Marshal(snapshot{Sessions: sessions, Leases: v.Leases()})
}

// Restore replaces the state with one Snapshot returned.
func (v *View) Restore(b []byte) error {
	var snap snapshot
	if err := json.Unmarshal(b, &snap); err != nil {
		return fmt.Errorf("lease: restore: %w", err)
	}
	sessions := agentsession.NewView()
	if err := sessions.Restore(snap.Sessions); err != nil {
		return fmt.Errorf("lease: restore: %w", err)
	}
	leases := make(map[string]*Lease, len(snap.Leases))
	for _, l := range snap.Leases {
		if _, ok := leases[l.ID]; ok {
			return errors.New("lease: restore: a lease is in the snapshot twice")
		}
		if !l.State.Valid() {
			return fmt.Errorf("lease: restore: lease %q is in state %q", l.ID, l.State)
		}
		leases[l.ID] = &l
	}
	v.leases, v.sessions = leases, sessions
	return nil
}
