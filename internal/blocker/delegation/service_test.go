package delegation_test

import (
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/blocker"
	"github.com/marcelomatao/dispatchyard/internal/blocker/delegation"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/identity/role"
	"github.com/marcelomatao/dispatchyard/internal/store/memory"
)

var now = time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)

type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// registry is acme's and globex's registered agents.
func registered(c eventlog.CustomerID, name string) bool {
	agents := map[eventlog.CustomerID][]string{
		"acme":   {"release-manager", "deployer", "tester", "builder"},
		"globex": {"other-manager", "deployer"},
	}
	return slices.Contains(agents[c], name)
}

var (
	admin    = role.NewIdentity("root@example.com", 0, role.Admin)
	manager  = delegation.Agent{Customer: "acme", Name: "release-manager"}
	deployer = blocker.Blocker{ID: "blk_1", Customer: "acme", Agent: "deployer", Level: blocker.LevelC}
)

func newService(t *testing.T) (*delegation.Service, *fakeClock, *memory.Store) {
	t.Helper()
	clock, store := &fakeClock{t: now.Add(300 * time.Millisecond)}, memory.New()
	return delegation.NewService(store, delegation.Options{Clock: clock.Now, Registered: registered}), clock, store
}

func stagingRequest() delegation.Request {
	return delegation.Request{
		Customer: "acme", Agent: "release-manager", MaxLevel: blocker.LevelC,
		Scope: delegation.Scope{Agents: []string{"deployer", "tester"}}, ExpiresAt: now.Add(24 * time.Hour),
	}
}

func TestDelegateRecordsTheDelegation(t *testing.T) {
	s, _, store := newService(t)
	d, err := s.Delegate(t.Context(), admin, stagingRequest())
	if err != nil {
		t.Fatal(err)
	}
	if d.ID == "" || d.Customer != "acme" || d.Agent != "release-manager" || d.MaxLevel != blocker.LevelC ||
		!slices.Equal(d.Scope.Agents, []string{"deployer", "tester"}) || d.By != "root@example.com" ||
		!d.GrantedAt.Equal(now) || !d.ExpiresAt.Equal(now.Add(24*time.Hour)) || !d.RevokedAt.IsZero() {
		t.Errorf("Delegate = %+v", d)
	}
	events, err := store.Read(t.Context(), "acme", 1, 10)
	if err != nil || len(events) != 1 || events[0].Type != delegation.GrantedType || events[0].Subject != d.ID {
		t.Fatalf("the log holds %+v, %v", events, err)
	}
	list, err := s.List(t.Context(), "acme")
	if err != nil || len(list) != 1 || list[0].ID != d.ID {
		t.Errorf("List = %+v, %v", list, err)
	}
	// A new service on the same log sees it: the log is the truth.
	again := delegation.NewService(store, delegation.Options{Clock: func() time.Time { return now }, Registered: registered})
	if _, ok, err := again.MayAnswer(t.Context(), manager, deployer); err != nil || !ok {
		t.Errorf("a new service: MayAnswer = %v, %v", ok, err)
	}
}

// Only an admin delegates and revokes.
func TestOnlyAnAdminDelegates(t *testing.T) {
	for _, id := range []role.Identity{
		role.NewIdentity("op@example.com", role.LevelD, role.Operator),
		role.NewIdentity("v@example.com", 0, role.Viewer),
		role.NewIdentity("a@example.com", 0, role.Auditor),
		role.LocalOwner("uid=1000"),
		role.NewIdentity("x", 0),
		role.NewIdentity("", 0, role.Admin),
	} {
		t.Run(id.Name, func(t *testing.T) {
			s, _, store := newService(t)
			if _, err := s.Delegate(t.Context(), id, stagingRequest()); !errors.Is(err, delegation.ErrForbidden) {
				t.Errorf("Delegate: %v, want ErrForbidden", err)
			}
			d, err := s.Delegate(t.Context(), admin, stagingRequest())
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.Revoke(t.Context(), id, "acme", d.ID); !errors.Is(err, delegation.ErrForbidden) {
				t.Errorf("Revoke: %v, want ErrForbidden", err)
			}
			if events, _ := store.Read(t.Context(), "acme", 1, 10); len(events) != 1 {
				t.Errorf("a refusal recorded something: %d events", len(events))
			}
		})
	}
}

func TestDelegateRefusesARequestThatBreaksARule(t *testing.T) {
	tests := map[string]func(*delegation.Request){
		"no customer":                 func(r *delegation.Request) { r.Customer = "" },
		"an unregistered manager":     func(r *delegation.Request) { r.Agent = "ghost" },
		"a manager of another":        func(r *delegation.Request) { r.Agent = "other-manager" },
		"no manager":                  func(r *delegation.Request) { r.Agent = "" },
		"level D":                     func(r *delegation.Request) { r.MaxLevel = blocker.LevelD },
		"level B":                     func(r *delegation.Request) { r.MaxLevel = blocker.LevelB },
		"level A":                     func(r *delegation.Request) { r.MaxLevel = blocker.LevelA },
		"no level":                    func(r *delegation.Request) { r.MaxLevel = 0 },
		"a level past D":              func(r *delegation.Request) { r.MaxLevel = blocker.LevelD + 1 },
		"an empty scope":              func(r *delegation.Request) { r.Scope.Agents = nil },
		"an unregistered agent":       func(r *delegation.Request) { r.Scope.Agents = []string{"deployer", "ghost"} },
		"an agent named twice":        func(r *delegation.Request) { r.Scope.Agents = []string{"deployer", "deployer"} },
		"the manager itself in scope": func(r *delegation.Request) { r.Scope.Agents = []string{"release-manager"} },
		"an empty name in scope":      func(r *delegation.Request) { r.Scope.Agents = []string{""} },
		"too many agents": func(r *delegation.Request) {
			r.Scope.Agents = slices.Repeat([]string{"deployer"}, delegation.MaxScopeAgents+1)
		},
		"no expiry":          func(r *delegation.Request) { r.ExpiresAt = time.Time{} },
		"an expiry passed":   func(r *delegation.Request) { r.ExpiresAt = now },
		"an expiry too late": func(r *delegation.Request) { r.ExpiresAt = now.Add(delegation.MaxTTL + time.Second) },
	}
	for name, change := range tests {
		t.Run(name, func(t *testing.T) {
			s, _, store := newService(t)
			req := stagingRequest()
			change(&req)
			if _, err := s.Delegate(t.Context(), admin, req); !errors.Is(err, delegation.ErrInvalid) {
				t.Errorf("Delegate: %v, want ErrInvalid", err)
			}
			if events, _ := store.Read(t.Context(), req.Customer, 1, 10); len(events) != 0 {
				t.Errorf("a refusal recorded %d events", len(events))
			}
		})
	}
	s, _, _ := newService(t)
	req := stagingRequest()
	req.ExpiresAt = now.Add(delegation.MaxTTL)
	if _, err := s.Delegate(t.Context(), admin, req); err != nil {
		t.Errorf("the longest expiry: %v", err)
	}
}

// A registry that is not given registers no agent, so nothing is delegated.
func TestDelegateWithNoRegistryRefusesAll(t *testing.T) {
	s := delegation.NewService(memory.New(), delegation.Options{Clock: func() time.Time { return now }})
	if _, err := s.Delegate(t.Context(), admin, stagingRequest()); !errors.Is(err, delegation.ErrInvalid) {
		t.Errorf("Delegate: %v, want ErrInvalid", err)
	}
}

// The scope is the caller's: changing the request's slice after Delegate
// changes nothing.
func TestDelegateCopiesTheScope(t *testing.T) {
	s, _, _ := newService(t)
	req := stagingRequest()
	d, err := s.Delegate(t.Context(), admin, req)
	if err != nil {
		t.Fatal(err)
	}
	req.Scope.Agents[0], d.Scope.Agents[1] = "builder", "builder"
	builder := deployer
	builder.Agent = "builder"
	if _, ok, _ := s.MayAnswer(t.Context(), manager, builder); ok {
		t.Error("changing a slice after Delegate widened the scope")
	}
}

func TestRevokeEndsTheDelegation(t *testing.T) {
	s, clock, store := newService(t)
	d, err := s.Delegate(t.Context(), admin, stagingRequest())
	if err != nil {
		t.Fatal(err)
	}
	if _, ok, err := s.MayAnswer(t.Context(), manager, deployer); err != nil || !ok {
		t.Fatalf("before the revocation: MayAnswer = %v, %v", ok, err)
	}
	clock.Advance(time.Minute)
	other := role.NewIdentity("admin2@example.com", 0, role.Admin)
	r, err := s.Revoke(t.Context(), other, "acme", d.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !r.RevokedAt.Equal(clock.Now().Truncate(time.Second)) || r.RevokedBy != "admin2@example.com" {
		t.Errorf("Revoke = %+v", r)
	}
	if _, ok, err := s.MayAnswer(t.Context(), manager, deployer); err != nil || ok {
		t.Errorf("after the revocation: MayAnswer = %v, %v", ok, err)
	}
	// Revoking it again records nothing more.
	if _, err := s.Revoke(t.Context(), admin, "acme", d.ID); err != nil {
		t.Errorf("revoking again: %v", err)
	}
	if events, _ := store.Read(t.Context(), "acme", 1, 10); len(events) != 2 {
		t.Errorf("the log holds %d events, want 2", len(events))
	}
	if _, err := s.Revoke(t.Context(), admin, "acme", "dlg_none"); !errors.Is(err, delegation.ErrNotFound) {
		t.Errorf("revoking an unknown one: %v, want ErrNotFound", err)
	}
	if _, err := s.Revoke(t.Context(), admin, "globex", d.ID); !errors.Is(err, delegation.ErrNotFound) {
		t.Errorf("revoking it in another customer: %v, want ErrNotFound", err)
	}
}

func TestMayAnswerFollowsTheClock(t *testing.T) {
	s, clock, _ := newService(t)
	if _, err := s.Delegate(t.Context(), admin, stagingRequest()); err != nil {
		t.Fatal(err)
	}
	d, ok, err := s.MayAnswer(t.Context(), manager, deployer)
	if err != nil || !ok || d.Agent != "release-manager" {
		t.Fatalf("MayAnswer = %+v, %v, %v", d, ok, err)
	}
	outOfScope := deployer
	outOfScope.Agent = "builder"
	if _, ok, _ := s.MayAnswer(t.Context(), manager, outOfScope); ok {
		t.Error("an agent out of scope may be answered")
	}
	levelD := deployer
	levelD.Level = blocker.LevelD
	if _, ok, _ := s.MayAnswer(t.Context(), manager, levelD); ok {
		t.Error("level D may be answered by a manager agent")
	}
	clock.Advance(24 * time.Hour)
	if _, ok, _ := s.MayAnswer(t.Context(), manager, deployer); ok {
		t.Error("an expired delegation still holds")
	}
}
