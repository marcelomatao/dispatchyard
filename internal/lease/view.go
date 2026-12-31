package lease

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/agentsession"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/learned"
	"github.com/marcelomatao/dispatchyard/internal/resource"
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
	// Model is what the broker chose for a model call, empty when its agent
	// chooses, and Explored whether it is another than the best.
	Model    string `json:"model,omitempty"`
	Explored bool   `json:"explored,omitempty"`
	// Room is what the grant holds on its machine for the step: Room's
	// memory is the step's cap.
	Room Room `json:"room"`
	// Used is what the step used, as given at release.
	Used        Amounts   `json:"used"`
	RequestedAt time.Time `json:"requested_at"`
	// GrantedAt is when it was granted, if it was.
	GrantedAt time.Time `json:"granted_at"`
	// MovedAt is when it last moved.
	MovedAt time.Time `json:"moved_at"`
	// Asked is what its owner is asked about, until the owner answers or
	// the session heartbeats again; AskedAt is when it was last asked.
	Asked   string    `json:"asked"`
	AskedAt time.Time `json:"asked_at"`
	// Change is the size of the change its step made, as its agent
	// claimed it at release; nil if it claimed none.
	Change *Change `json:"change,omitempty"`
	// OverUsual is set for a change far above what was usual for its class
	// when it was claimed, to the lines that 95% of the class's stay within:
	// a person is to review it.
	OverUsual uint64 `json:"over_usual,omitempty"`
	// StartHash is the SHA-256 of its start token, in hex; empty for a
	// lease requested without one.
	StartHash string `json:"start_hash,omitempty"`
	// Peak is the most memory its step used, as the node agent of its
	// machine, or its runner, measured it; nil until measured. It may count
	// file caches the kernel can take back, unless PeakWithoutCaches.
	Peak              *uint64 `json:"peak,omitempty"`
	PeakWithoutCaches bool    `json:"peak_without_caches,omitempty"`
	// StartedAt is when its step started, and EndedAt when it was measured
	// or said how it went, or else released: zero until then. Where a
	// runner's outcome took the place of its agent's, it is that one's time.
	// The step of a lease that holds a queue starts once it is in its pod:
	// what it waited in the queue is no part of its run.
	StartedAt time.Time `json:"started_at,omitzero"`
	EndedAt   time.Time `json:"ended_at,omitzero"`
	// EndSeenAt is when its machine's node agent or its runner first said
	// that its step had ended: zero while only its agent did.
	EndSeenAt time.Time `json:"end_seen_at,omitzero"`
	// Outcome is Succeeded or Failed, once known, and OutcomeBy the actor
	// who said so.
	Outcome   string `json:"outcome,omitempty"`
	OutcomeBy string `json:"outcome_by,omitempty"`
	// Pod is the uid of the Kubernetes pod its step runs in, as its
	// runner placed it; empty for a step that is not in a pod.
	Pod string `json:"pod,omitempty"`
	// Node is the node the pod is on, when the lease holds a queue, whose
	// own scheduler picked it, and not the node itself.
	Node string `json:"node,omitempty"`
	// Queue says that Machine is a queue of another scheduler's, and not a
	// machine.
	Queue bool `json:"queue,omitempty"`
	// KeyID is the vault's id of the key issued for its model account as
	// its step started, never the key; KeyExpiresAt is when the key stops
	// working by itself, and KeyRevoked whether it was revoked.
	KeyID        string    `json:"key_id,omitempty"`
	KeyExpiresAt time.Time `json:"key_expires_at,omitzero"`
	KeyRevoked   bool      `json:"key_revoked,omitempty"`
}

// View is one customer's leases, built from the log (every one that is not
// released, and the latest of the others: see forget.go), with the agents'
// sessions they are for, the machines and model accounts they hold, which
// machines are tight under its policy, and what was learned. Make one with NewView.
// It is a views.View: it changes only by Apply.
type View struct {
	policy    Policy
	customer  eventlog.CustomerID
	leases    map[string]*Lease
	open      map[string]*Lease // those of leases that are not released
	fresh     int               // releases since the view last forgot any
	forgotten int
	keepAll   bool
	sessions  *agentsession.View
	resources *resource.View
	tight     map[string]bool
	learned   *learned.View
	// explored says of each class's last calls that the broker chose the
	// model of, oldest first, which it explored with.
	explored map[string][]bool
}

var _ views.View = (*View)(nil)

// NewView returns an empty view.
func NewView() *View { return newView(DefaultPolicy()) }

func newView(p Policy) *View {
	return &View{policy: p, leases: make(map[string]*Lease), open: make(map[string]*Lease), sessions: agentsession.NewView(),
		resources: resource.NewView(), tight: make(map[string]bool), learned: learned.NewView(),
		explored: make(map[string][]bool)}
}

// Apply changes the view by one event. The agent sessions' events go to
// the sessions' own view, and the reports of machines and accounts to the
// resources' own, which also moves a machine between its bands; other
// kinds leave it as it was. An event of
// its own that it cannot read, that names a lease it does not hold, or
// that moves a lease in a way a lease cannot move, is an error: the log
// disagrees with itself. Once it has forgotten leases, what is said of a
// released lease that it does not hold is left out instead.
func (v *View) Apply(e eventlog.Event) error {
	v.customer = e.Customer // a view is of one customer's log
	switch e.Type {
	case resource.TypeMachineReported, resource.TypeAccountReported:
		if err := v.resources.Apply(e); err != nil {
			return err
		}
		if m, ok := v.resources.Machine(e.Subject); ok && e.Type == resource.TypeMachineReported {
			v.tight[m.Name] = v.policy.tight(v.tight[m.Name], m.Memory.Total-m.Memory.Free, m.Memory.Total,
				m.Disk.Total-m.Disk.Free, m.Disk.Total)
		}
	case learned.LearnedType, learned.RolledBackType:
		return v.learned.Apply(e)
	case TypeRequested:
		var d requestedData
		if err := decode(e, &d); err != nil {
			return err
		}
		if _, ok := v.leases[d.LeaseID]; ok {
			return fmt.Errorf("lease: lease %q requested twice", d.LeaseID)
		}
		l := &Lease{
			ID: d.LeaseID, SessionID: d.SessionID, Agent: d.Agent, Owner: d.Owner, Step: d.Step,
			Estimate: d.Estimate, State: Requested, RequestedAt: e.Time, MovedAt: e.Time, StartHash: d.StartHash,
		}
		v.hold(l)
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
		l.Machine, l.Account, l.LapsesAt, l.Reason, l.GrantedAt = d.Machine, d.Account, d.LapsesAt, "", e.Time
		l.Model, l.Explored, l.Queue = d.Model, d.Explored, d.Queue
		if d.Model != "" {
			v.noteExplored(l.Step.TaskClass, d.Explored)
		}
		switch {
		case d.Room != nil:
			l.Room = *d.Room
		case d.Machine != "": // granted before grants held their room
			l.Room = v.policy.size(l.Step.Kind, l.Estimate)
		}
	case TypeStarted:
		var d startedData
		l, err := v.move(e, &d, &d.LeaseID, Running)
		if err != nil {
			return err
		}
		if !l.Queue {
			l.StartedAt = e.Time
		}
	case TypeReleased:
		var d releasedData
		l, err := v.move(e, &d, &d.LeaseID, Released)
		if err != nil {
			return err
		}
		if d.Reason != ReasonReleased && d.Reason != ReasonLapsed && d.Reason != ReasonOwner {
			return fmt.Errorf("lease: lease %q released for %q, which is no reason", d.LeaseID, d.Reason)
		}
		l.Reason, l.Used, l.Asked = d.Reason, d.Used, ""
		l.ended(e.Time)
		v.released(l)
	case TypeTakenBack:
		var d reasonData
		l, err := v.move(e, &d, &d.LeaseID, TakenBack)
		if err != nil {
			return err
		}
		l.Reason = d.Reason
	case TypeOwnerAsked:
		var d reasonData
		l, err := v.held(e, &d, &d.LeaseID)
		if err != nil {
			return err
		}
		l.Asked, l.AskedAt = d.Reason, e.Time
	case TypeChangeClaimed:
		var d changeData
		if err := decode(e, &d); err != nil {
			return err
		}
		l, ok := v.leases[d.LeaseID]
		if !ok && v.forgotten > 0 {
			return nil
		}
		if !ok || l.State != Released || l.Change != nil {
			return fmt.Errorf("lease: a change claimed for lease %q, which is not released or has one", d.LeaseID)
		}
		l.Change, l.OverUsual = &d.Change, d.OverUsual
	case TypeMeasured:
		var d measuredData
		if err := decode(e, &d); err != nil {
			return err
		}
		l, ok := v.leases[d.LeaseID]
		if !ok && v.forgotten > 0 {
			return nil
		}
		if !ok || !l.on(d.Machine) || l.Peak != nil {
			return fmt.Errorf("lease: lease %q measured by machine %q, which it does not hold, or twice",
				d.LeaseID, d.Machine)
		}
		l.Peak, l.PeakWithoutCaches = &d.PeakMemoryBytes, d.WithoutCaches
		l.ended(e.Time)
		l.endSeen(e.Time)
	case TypeOutcome:
		var d outcomeData
		if err := decode(e, &d); err != nil {
			return err
		}
		l, ok := v.leases[d.LeaseID]
		if !ok && v.forgotten > 0 {
			return nil
		}
		if !ok || !l.takesOutcome(e.Actor) || (d.Outcome != Succeeded && d.Outcome != Failed) {
			return fmt.Errorf("lease: an outcome %q of lease %q, whose step never started, or that has one", d.Outcome, d.LeaseID)
		}
		if l.OutcomeBy != "" {
			l.EndedAt = e.Time // the runner saw the step end
		}
		l.Outcome, l.OutcomeBy = d.Outcome, e.Actor
		l.ended(e.Time)
		if strings.HasPrefix(e.Actor, runnerActor) {
			l.endSeen(e.Time)
		}
	case TypePlaced:
		var d placedData
		if err := decode(e, &d); err != nil {
			return err
		}
		l, ok := v.leases[d.LeaseID]
		if !ok && v.forgotten > 0 {
			return nil
		}
		if !ok || l.Machine == "" || l.Machine != d.Machine || l.Pod != "" || !podUID.MatchString(d.PodUID) {
			return fmt.Errorf("lease: lease %q placed in a pod on machine %q, which it does not hold, or twice", d.LeaseID, d.Machine)
		}
		l.Pod, l.Node = d.PodUID, d.Node
		if l.Queue {
			l.StartedAt = e.Time
		}
	case TypeKeyIssued, TypeKeyRevoked:
		return v.applyKey(e)
	case TypeKept:
		var d startedData
		l, err := v.held(e, &d, &d.LeaseID)
		if err != nil {
			return err
		}
		l.Asked = ""
	default:
		if err := v.sessions.Apply(e); err != nil {
			return err
		}
		// A heartbeat answers the question its silence raised.
		if e.Type == agentsession.TypeHeartbeat {
			for _, l := range v.open {
				if l.SessionID == e.Subject {
					l.Asked = ""
				}
			}
		}
	}
	return nil
}

// ended notes when l's step ended, by the first event that says so.
func (l *Lease) ended(at time.Time) {
	if l.EndedAt.IsZero() && !l.StartedAt.IsZero() {
		l.EndedAt = at
	}
}

// endSeen notes when l's step ended, by the first event of its node agent or
// its runner that says so.
func (l *Lease) endSeen(at time.Time) {
	if l.EndSeenAt.IsZero() && !l.StartedAt.IsZero() {
		l.EndSeenAt = at
	}
}

// takesOutcome reports whether l's step started and actor may say how it
// went: anyone while nobody has, and then a runner in place of the agent.
func (l Lease) takesOutcome(actor string) bool {
	isRunner := func(a string) bool { return strings.HasPrefix(a, runnerActor) }
	return !l.StartedAt.IsZero() && (l.OutcomeBy == "" || isRunner(actor) && !isRunner(l.OutcomeBy))
}

// held decodes e's data into d and returns the lease its id names, which
// must hold room.
func (v *View) held(e eventlog.Event, d any, id *string) (*Lease, error) {
	if err := decode(e, d); err != nil {
		return nil, err
	}
	l, ok := v.leases[*id]
	if !ok || !l.State.HoldsRoom() {
		return nil, fmt.Errorf("lease: %s names lease %q, which holds no room", e.Type, *id)
	}
	return l, nil
}

// Silent returns the leases holding room whose session was marked stale
// and whose owner has not been asked about it since. A session the view does
// not hold went stale long ago, as when a lease waited in the queue for longer
// than a stale session is kept: its lease's owner is asked once.
func (v *View) Silent() []Lease {
	return some(v.open, func(l *Lease) bool {
		if !l.State.HoldsRoom() {
			return false
		}
		s, ok := v.sessions.Session(l.SessionID)
		if !ok {
			return l.AskedAt.IsZero()
		}
		return s.Stale && l.AskedAt.Before(s.MarkedStaleAt)
	})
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

// Leases returns every lease the view holds, released ones too, by when it was
// requested.
func (v *View) Leases() []Lease { return some(v.leases, func(*Lease) bool { return true }) }

// Open returns every lease that is not released, by when it was requested.
func (v *View) Open() []Lease { return some(v.open, func(*Lease) bool { return true }) }

// Lapsed returns the granted leases whose grant lapsed by now unstarted.
func (v *View) Lapsed(now time.Time) []Lease {
	return some(v.open, func(l *Lease) bool { return l.State == Granted && !now.Before(l.LapsesAt) })
}

// Tight reports whether the machine called name is tight.
func (v *View) Tight(name string) bool { return v.tight[name] }

// Session returns the agent session with the given id.
func (v *View) Session(id string) (agentsession.Session, bool) { return v.sessions.Session(id) }

type snapshot struct {
	Sessions  json.RawMessage   `json:"sessions"`
	Resources json.RawMessage   `json:"resources"`
	Tight     []string          `json:"tight"`
	Leases    []Lease           `json:"leases"`
	Fresh     int               `json:"fresh,omitempty"`
	Forgotten int               `json:"forgotten,omitempty"`
	Learned   json.RawMessage   `json:"learned"`
	Explored  map[string][]bool `json:"explored,omitempty"`
}

// Snapshot returns the whole state.
func (v *View) Snapshot() ([]byte, error) {
	sessions, err := v.sessions.Snapshot()
	if err != nil {
		return nil, err
	}
	resources, err := v.resources.Snapshot()
	if err != nil {
		return nil, err
	}
	var tight []string
	for name, t := range v.tight {
		if t {
			tight = append(tight, name)
		}
	}
	slices.Sort(tight)
	values, err := v.learned.Snapshot()
	if err != nil {
		return nil, err
	}
	return json.Marshal(snapshot{Sessions: sessions, Resources: resources, Tight: tight, Leases: v.Leases(),
		Fresh: v.fresh, Forgotten: v.forgotten, Learned: values, Explored: v.explored})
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
	resources := resource.NewView()
	if err := resources.Restore(snap.Resources); err != nil {
		return fmt.Errorf("lease: restore: %w", err)
	}
	values := learned.NewView()
	if err := values.Restore(snap.Learned); err != nil {
		return fmt.Errorf("lease: restore: %w", err)
	}
	tight := make(map[string]bool, len(snap.Tight))
	for _, name := range snap.Tight {
		tight[name] = true
	}
	leases, open := make(map[string]*Lease, len(snap.Leases)), make(map[string]*Lease)
	for _, l := range snap.Leases {
		if _, ok := leases[l.ID]; ok {
			return errors.New("lease: restore: a lease is in the snapshot twice")
		}
		if !l.State.Valid() {
			return fmt.Errorf("lease: restore: lease %q is in state %q", l.ID, l.State)
		}
		leases[l.ID] = &l
		if l.State != Released {
			open[l.ID] = &l
		}
	}
	if snap.Explored == nil {
		snap.Explored = make(map[string][]bool)
	}
	v.leases, v.open, v.fresh, v.forgotten = leases, open, snap.Fresh, snap.Forgotten
	v.sessions, v.resources, v.tight, v.learned, v.explored = sessions, resources, tight, values, snap.Explored
	return nil
}
