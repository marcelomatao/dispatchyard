package delegation

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/blocker"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/identity/role"
)

// Limits of a delegation.
const (
	// MaxScopeAgents is the most agents one delegation may name.
	MaxScopeAgents = 64
	// MaxTTL is the longest a delegation may hold.
	MaxTTL = 90 * 24 * time.Hour
)

var (
	// ErrForbidden is returned when the caller is not an admin.
	ErrForbidden = errors.New("delegation: only an admin may delegate or revoke")
	// ErrInvalid is returned for a request that breaks a rule.
	ErrInvalid = errors.New("delegation: invalid request")
	// ErrNotFound is returned for a delegation the customer does not have.
	ErrNotFound = errors.New("delegation: no such delegation")
)

// Options configure NewService.
type Options struct {
	// Clock gives the time of a delegation and of a decision. Nil means
	// time.Now.
	Clock func() time.Time
	// Registered reports whether name is a registered agent of customer c.
	// Nil means none is, so every delegation is refused.
	Registered func(c eventlog.CustomerID, name string) bool
}

// Request asks for a delegation: that the registered manager agent Agent
// of Customer may answer, up to MaxLevel, the blockers of the agents in
// Scope, until ExpiresAt.
type Request struct {
	Customer  eventlog.CustomerID
	Agent     string
	MaxLevel  blocker.Level
	Scope     Scope
	ExpiresAt time.Time
}

// Service records admins' delegations in each customer's log and decides
// from them. It decides from the log's head and appends after it
// (views.Runner.Append), so brokers sharing a log agree. It is safe for
// concurrent use.
type Service struct {
	logs       *logs
	clock      func() time.Time
	registered func(eventlog.CustomerID, string) bool
}

// NewService returns a Service on store.
func NewService(store eventlog.Store, opts Options) *Service {
	s := &Service{logs: newLogs(store), clock: opts.Clock, registered: opts.Registered}
	if s.clock == nil {
		s.clock = time.Now
	}
	if s.registered == nil {
		s.registered = func(eventlog.CustomerID, string) bool { return false }
	}
	return s
}

// Delegate records the delegation req asks for, by admin, granted now and
// in whole seconds. It returns ErrForbidden when admin is not an admin and
// ErrInvalid for a request that breaks a rule: the manager and every agent
// in the scope must be registered agents of the customer, the scope names
// 1 to MaxScopeAgents agents, each once and never the manager itself, the
// level is one a manager agent may answer, and the expiry is after now and
// at most MaxTTL away.
func (s *Service) Delegate(ctx context.Context, admin role.Identity, req Request) (Delegation, error) {
	if !mayManage(admin) {
		return Delegation{}, ErrForbidden
	}
	now := s.clock().UTC().Truncate(time.Second)
	if err := s.check(req, now); err != nil {
		return Delegation{}, err
	}
	d := Delegation{
		ID: "dlg_" + rand.Text(), Customer: req.Customer, Agent: req.Agent, MaxLevel: req.MaxLevel,
		Scope: Scope{Agents: slices.Clone(req.Scope.Agents)}, By: admin.Name,
		GrantedAt: now, ExpiresAt: req.ExpiresAt.UTC().Truncate(time.Second),
	}
	e, err := grantedEvent(d)
	if err != nil {
		return Delegation{}, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	err = s.logs.append(ctx, d.Customer, func(*View) ([]eventlog.Event, error) { return []eventlog.Event{e}, nil })
	if err != nil {
		return Delegation{}, err
	}
	return d.clone(), nil
}

// Revoke ends customer c's delegation id, by admin, and returns it as it
// now stands. Revoking a revoked delegation records nothing. It returns
// ErrForbidden when admin is not an admin and ErrNotFound when c has no
// such delegation.
func (s *Service) Revoke(ctx context.Context, admin role.Identity, c eventlog.CustomerID, id string) (Delegation, error) {
	if !mayManage(admin) {
		return Delegation{}, ErrForbidden
	}
	at := s.clock().UTC().Truncate(time.Second)
	var out Delegation
	err := s.logs.append(ctx, c, func(v *View) ([]eventlog.Event, error) {
		d, ok := v.Delegation(id)
		if !ok {
			return nil, ErrNotFound
		}
		out = d
		if !d.RevokedAt.IsZero() {
			return nil, nil
		}
		e, err := revokedEvent(c, id, admin.Name, at)
		if err != nil {
			return nil, err
		}
		out.RevokedAt, out.RevokedBy = e.Time, admin.Name
		return []eventlog.Event{e}, nil
	})
	if err != nil {
		return Delegation{}, err
	}
	return out, nil
}

// List returns customer c's delegations, revoked and expired ones too, in
// the order they were granted.
func (s *Service) List(ctx context.Context, c eventlog.CustomerID) ([]Delegation, error) {
	var out []Delegation
	err := s.logs.read(ctx, c, func(v *View) { out = v.Delegations() })
	return out, err
}

// MayAnswer is MayAgentAnswer over agent's customer's delegations as the
// log holds them, at the service's clock.
func (s *Service) MayAnswer(ctx context.Context, agent Agent, b blocker.Blocker) (Delegation, bool, error) {
	ds, err := s.List(ctx, agent.Customer)
	if err != nil {
		return Delegation{}, false, err
	}
	d, ok := MayAgentAnswer(ds, agent, b, s.clock())
	return d, ok, nil
}

// check applies Delegate's rules to req at now.
func (s *Service) check(req Request, now time.Time) error {
	c := req.Customer
	switch {
	case c == "" || req.Agent == "" || !s.registered(c, req.Agent):
		return invalidf("the manager is not a registered agent of the customer")
	case req.MaxLevel != agentLevel:
		return invalidf("a manager agent may be delegated level %s only", agentLevel)
	case len(req.Scope.Agents) == 0 || len(req.Scope.Agents) > MaxScopeAgents:
		return invalidf("the scope names no agent or more than %d", MaxScopeAgents)
	case !req.ExpiresAt.After(now) || req.ExpiresAt.Sub(now) > MaxTTL:
		return invalidf("the expiry is not after now and within %v", MaxTTL)
	}
	for i, a := range req.Scope.Agents {
		switch {
		case a == req.Agent:
			return invalidf("the scope names the manager itself")
		case a == "" || !s.registered(c, a):
			return invalidf("the scope names %q, not a registered agent of the customer", a)
		case slices.Contains(req.Scope.Agents[:i], a):
			return invalidf("the scope names %q twice", a)
		}
	}
	return nil
}

// mayManage reports whether id may delegate: an admin with a name to
// record.
func mayManage(id role.Identity) bool { return role.Allows(id, role.Manage) && id.Name != "" }

func invalidf(format string, args ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{ErrInvalid}, args...)...)
}
