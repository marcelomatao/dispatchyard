package delegation

import (
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/blocker"
	"github.com/marcelomatao/dispatchyard/internal/blocker/answer"
)

var now = time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)

// staging is the delegation the tests start from: the release manager of
// acme may answer level C for the deploy and test agents, for a day.
func staging() Delegation {
	return Delegation{
		ID: "dlg_1", Customer: "acme", Agent: "release-manager", MaxLevel: blocker.LevelC,
		Scope: Scope{Agents: []string{"deployer", "tester"}},
		By:    "root@example.com", GrantedAt: now.Add(-time.Hour), ExpiresAt: now.Add(23 * time.Hour),
	}
}

func blockerOf(agent string, l blocker.Level) blocker.Blocker {
	return blocker.Blocker{ID: "blk_1", Customer: "acme", Agent: agent, Level: l}
}

var manager = Agent{Customer: "acme", Name: "release-manager"}

// TestMayAgentAnswerScopeAndLevel is the table of scope and level: a manager
// agent answers level C for the agents in its scope, and nothing else.
func TestMayAgentAnswerScopeAndLevel(t *testing.T) {
	tests := []struct {
		name    string
		ds      func() []Delegation
		agent   Agent
		blocker blocker.Blocker
		want    bool
	}{
		{"level C of an agent in scope", one(nil), manager, blockerOf("deployer", blocker.LevelC), true},
		{"level C of the other agent in scope", one(nil), manager, blockerOf("tester", blocker.LevelC), true},
		{"an agent out of scope", one(nil), manager, blockerOf("builder", blocker.LevelC), false},
		{"its own blocker", one(func(d *Delegation) {
			d.Scope.Agents = append(d.Scope.Agents, "release-manager")
		}), manager, blockerOf("release-manager", blocker.LevelC), false},
		{"level D", one(nil), manager, blockerOf("deployer", blocker.LevelD), false},
		{"level D with a delegation claiming D", one(func(d *Delegation) { d.MaxLevel = blocker.LevelD }),
			manager, blockerOf("deployer", blocker.LevelD), false},
		{"level C with a delegation claiming D", one(func(d *Delegation) { d.MaxLevel = blocker.LevelD }),
			manager, blockerOf("deployer", blocker.LevelC), false},
		{"level C with a delegation past D", one(func(d *Delegation) { d.MaxLevel = blocker.LevelD + 1 }),
			manager, blockerOf("deployer", blocker.LevelC), false},
		{"level B", one(nil), manager, blockerOf("deployer", blocker.LevelB), false},
		{"level A", one(nil), manager, blockerOf("deployer", blocker.LevelA), false},
		{"no level", one(nil), manager, blockerOf("deployer", 0), false},
		{"a level past D", one(nil), manager, blockerOf("deployer", blocker.LevelD+1), false},
		{"a delegation up to B, level C", one(func(d *Delegation) { d.MaxLevel = blocker.LevelB }),
			manager, blockerOf("deployer", blocker.LevelC), false},
		{"a delegation with no level", one(func(d *Delegation) { d.MaxLevel = 0 }),
			manager, blockerOf("deployer", blocker.LevelC), false},
		{"another agent holding no delegation", one(nil), Agent{Customer: "acme", Name: "deployer"},
			blockerOf("tester", blocker.LevelC), false},
		{"the same name in another customer", one(nil), Agent{Customer: "globex", Name: "release-manager"},
			blocker.Blocker{ID: "blk_1", Customer: "globex", Agent: "deployer", Level: blocker.LevelC}, false},
		{"a blocker of another customer", one(nil), manager,
			blocker.Blocker{ID: "blk_1", Customer: "globex", Agent: "deployer", Level: blocker.LevelC}, false},
		{"a delegation recorded under another customer", one(func(d *Delegation) { d.Customer = "globex" }),
			manager, blockerOf("deployer", blocker.LevelC), false},
		{"expired", one(func(d *Delegation) { d.ExpiresAt = now }), manager, blockerOf("deployer", blocker.LevelC), false},
		{"a second before it expires", one(func(d *Delegation) { d.ExpiresAt = now.Add(time.Second) }),
			manager, blockerOf("deployer", blocker.LevelC), true},
		{"not yet granted", one(func(d *Delegation) { d.GrantedAt = now.Add(time.Second) }),
			manager, blockerOf("deployer", blocker.LevelC), false},
		{"revoked", one(func(d *Delegation) { d.RevokedAt = now.Add(-time.Minute) }),
			manager, blockerOf("deployer", blocker.LevelC), false},
		{"revoked later than now", one(func(d *Delegation) { d.RevokedAt = now.Add(time.Minute) }),
			manager, blockerOf("deployer", blocker.LevelC), false},
		{"an empty scope", one(func(d *Delegation) { d.Scope.Agents = nil }),
			manager, blockerOf("deployer", blocker.LevelC), false},
		{"an empty agent name in scope, an agent with no name", one(func(d *Delegation) { d.Scope.Agents = []string{""} }),
			manager, blockerOf("", blocker.LevelC), false},
		{"an empty manager name", one(func(d *Delegation) { d.Agent = "" }),
			Agent{Customer: "acme"}, blockerOf("deployer", blocker.LevelC), false},
		{"an empty customer", one(func(d *Delegation) { d.Customer = "" }),
			Agent{Name: "release-manager"}, blocker.Blocker{Agent: "deployer", Level: blocker.LevelC}, false},
		{"no delegations", func() []Delegation { return nil }, manager, blockerOf("deployer", blocker.LevelC), false},
		{"a revoked one beside one in force", func() []Delegation {
			old := staging()
			old.ID, old.RevokedAt = "dlg_0", now.Add(-time.Hour)
			return []Delegation{old, staging()}
		}, manager, blockerOf("deployer", blocker.LevelC), true},
		{"scopes of two delegations add up", func() []Delegation {
			other := staging()
			other.ID, other.Scope.Agents = "dlg_2", []string{"builder"}
			return []Delegation{staging(), other}
		}, manager, blockerOf("builder", blocker.LevelC), true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			d, ok := MayAgentAnswer(tc.ds(), tc.agent, tc.blocker, now)
			if ok != tc.want {
				t.Fatalf("MayAgentAnswer = %v, want %v", ok, tc.want)
			}
			if !ok && d.ID != "" {
				t.Errorf("a refusal returned delegation %q", d.ID)
			}
			if ok && (d.Agent != tc.agent.Name || !d.covers(tc.blocker.Agent)) {
				t.Errorf("MayAgentAnswer returned %+v, which does not cover the blocker", d)
			}
		})
	}
}

// one returns a list of the staging delegation, changed by change.
func one(change func(*Delegation)) func() []Delegation {
	return func() []Delegation {
		d := staging()
		if change != nil {
			change(&d)
		}
		return []Delegation{d}
	}
}

// TestLevelsFollowTheFixedLimits checks that the delegations take the
// levels a manager agent may answer from answer.KindMayAnswer, the one place
// that fixes them: a delegation reaches a level only where the manager
// agent's kind may answer it, whatever level the delegation claims.
func TestLevelsFollowTheFixedLimits(t *testing.T) {
	for claimed := blocker.Level(0); claimed <= blocker.LevelD+1; claimed++ {
		for l := blocker.Level(0); l <= blocker.LevelD+1; l++ {
			_, got := MayAgentAnswer(one(func(d *Delegation) { d.MaxLevel = claimed })(), manager,
				blockerOf("deployer", l), now)
			want := l <= claimed && answer.KindMayAnswer(answer.ManagerAgent, l) &&
				answer.KindMayAnswer(answer.ManagerAgent, claimed)
			if got != want {
				t.Errorf("a delegation claiming %d, a blocker at %d: %v, want %v", claimed, l, got, want)
			}
		}
	}
}

func TestMayAgentAnswerDoesNotChangeItsInput(t *testing.T) {
	ds := []Delegation{staging()}
	d, ok := MayAgentAnswer(ds, manager, blockerOf("deployer", blocker.LevelC), now)
	if !ok {
		t.Fatal("refused")
	}
	d.Scope.Agents[0] = "builder"
	if ds[0].Scope.Agents[0] != "deployer" {
		t.Error("changing the returned delegation changed the list it came from")
	}
}
