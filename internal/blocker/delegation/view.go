package delegation

import (
	"cmp"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/blocker"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/views"
)

// View is one customer's delegations, revoked ones included, built from the
// log. Make one with NewView. It is a views.View: it changes only by Apply.
type View struct {
	byID map[string]stored
}

var _ views.View = (*View)(nil)

// stored is a delegation as the view and its snapshot keep it, with the
// seq of the event that granted it, which orders them.
type stored struct {
	ID        string              `json:"id"`
	Seq       uint64              `json:"seq"`
	Customer  eventlog.CustomerID `json:"customer"`
	Agent     string              `json:"agent"`
	MaxLevel  blocker.Level       `json:"max_level"`
	Agents    []string            `json:"agents"`
	By        string              `json:"by"`
	GrantedAt time.Time           `json:"granted_at"`
	ExpiresAt time.Time           `json:"expires_at"`
	RevokedAt time.Time           `json:"revoked_at"`
	RevokedBy string              `json:"revoked_by"`
}

// NewView returns an empty view.
func NewView() *View { return &View{byID: make(map[string]stored)} }

// Apply changes the view by one event. A delegation granted twice, or a
// revocation of one never granted or already revoked, is ErrMalformed: the
// log disagrees with itself. Any other type of event leaves the view as it
// was.
func (v *View) Apply(e eventlog.Event) error {
	switch e.Type {
	case GrantedType:
		d, err := readGranted(e)
		if err != nil {
			return err
		}
		if _, ok := v.byID[d.ID]; ok {
			return malformedf(e, "delegation %s granted twice", d.ID)
		}
		v.byID[d.ID] = storedOf(d, e.Seq)
	case RevokedType:
		id, by, err := readRevoked(e)
		if err != nil {
			return err
		}
		s, ok := v.byID[id]
		if !ok || !s.RevokedAt.IsZero() {
			return malformedf(e, "delegation %s is not one in force to revoke", id)
		}
		s.RevokedAt, s.RevokedBy = e.Time.UTC(), by
		v.byID[id] = s
	}
	return nil
}

// Delegations returns every delegation, revoked and expired ones too, in
// the order they were granted.
func (v *View) Delegations() []Delegation {
	all := make([]stored, 0, len(v.byID))
	for _, s := range v.byID {
		all = append(all, s)
	}
	slices.SortFunc(all, func(a, b stored) int { return cmp.Compare(a.Seq, b.Seq) })
	out := make([]Delegation, len(all))
	for i, s := range all {
		out[i] = s.delegation()
	}
	return out
}

// Delegation returns the delegation with the given id.
func (v *View) Delegation(id string) (Delegation, bool) {
	s, ok := v.byID[id]
	return s.delegation(), ok
}

type viewSnapshot struct {
	Delegations []stored `json:"delegations"`
}

// Snapshot returns the whole state.
func (v *View) Snapshot() ([]byte, error) {
	snap := viewSnapshot{Delegations: make([]stored, 0, len(v.byID))}
	for _, s := range v.byID {
		snap.Delegations = append(snap.Delegations, s)
	}
	slices.SortFunc(snap.Delegations, func(a, b stored) int { return cmp.Compare(a.Seq, b.Seq) })
	return json.Marshal(snap)
}

// Restore replaces the state with one Snapshot returned.
func (v *View) Restore(b []byte) error {
	var snap viewSnapshot
	if err := json.Unmarshal(b, &snap); err != nil {
		return fmt.Errorf("delegation: restore: %w", err)
	}
	byID := make(map[string]stored, len(snap.Delegations))
	for _, s := range snap.Delegations {
		if _, ok := byID[s.ID]; ok {
			return fmt.Errorf("delegation: restore: %s is in the snapshot twice", s.ID)
		}
		byID[s.ID] = s
	}
	v.byID = byID
	return nil
}

func storedOf(d Delegation, seq uint64) stored {
	return stored{
		ID: d.ID, Seq: seq, Customer: d.Customer, Agent: d.Agent, MaxLevel: d.MaxLevel,
		Agents: slices.Clone(d.Scope.Agents), By: d.By, GrantedAt: d.GrantedAt, ExpiresAt: d.ExpiresAt,
		RevokedAt: d.RevokedAt, RevokedBy: d.RevokedBy,
	}
}

func (s stored) delegation() Delegation {
	if s.ID == "" {
		return Delegation{}
	}
	return Delegation{
		ID: s.ID, Customer: s.Customer, Agent: s.Agent, MaxLevel: s.MaxLevel,
		Scope: Scope{Agents: slices.Clone(s.Agents)}, By: s.By, GrantedAt: s.GrantedAt,
		ExpiresAt: s.ExpiresAt, RevokedAt: s.RevokedAt, RevokedBy: s.RevokedBy,
	}
}
