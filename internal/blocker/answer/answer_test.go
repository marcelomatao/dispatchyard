package answer

import (
	"testing"

	"github.com/marcelomatao/dispatchyard/internal/blocker"
	"github.com/marcelomatao/dispatchyard/internal/identity/role"
)

// A person's highest level is the highest role.MayAnswer allows them; an
// admin, whatever else they hold, gets none.
func TestPersonAnswerer(t *testing.T) {
	tests := []struct {
		name string
		id   role.Identity
		want blocker.Level
	}{
		{"operator up to B", role.NewIdentity("a", role.LevelB, role.Operator), blocker.LevelB},
		{"operator up to D", role.NewIdentity("a", role.LevelD, role.Operator), blocker.LevelD},
		{"local owner", role.LocalOwner("uid=1000"), blocker.LevelD},
		{"admin and operator", role.NewIdentity("a", role.LevelD, role.Admin, role.Operator), 0},
		{"viewer", role.NewIdentity("a", 0, role.Viewer), 0},
		{"no role", role.NewIdentity("a", role.LevelD), 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := PersonAnswerer(tc.id, "https://id.example.com", "sub-1")
			want := Answerer{Kind: Person, Name: tc.id.Name, Issuer: "https://id.example.com", Subject: "sub-1", MaxLevel: tc.want}
			if got != want {
				t.Errorf("PersonAnswerer = %+v, want %+v", got, want)
			}
		})
	}
}

// mayAnswer is role.MayAnswer for an operator holding the answerer's level.
func TestMayAnswer(t *testing.T) {
	for upTo := blocker.Level(0); upTo <= blocker.LevelD; upTo++ {
		a := Answerer{Kind: ManagerAgent, Name: "mgr", MaxLevel: upTo}
		for l := blocker.LevelA; l <= blocker.LevelD; l++ {
			if got, want := a.mayAnswer(l), upTo != 0 && l <= upTo; got != want {
				t.Errorf("up to %s: mayAnswer(%s) = %v, want %v", upTo, l, got, want)
			}
		}
		if a.mayAnswer(0) || a.mayAnswer(blocker.LevelD+1) {
			t.Errorf("up to %s: an invalid level may be answered", upTo)
		}
	}
}

// The two packages number their levels the same way.
func TestRoleLevelMatchesBlockerLevel(t *testing.T) {
	for l := blocker.LevelA; l <= blocker.LevelD; l++ {
		if roleLevel(l).String() != l.String() {
			t.Errorf("level %s is %s in package role", l, roleLevel(l))
		}
	}
}

func TestNames(t *testing.T) {
	for v, want := range map[interface{ String() string }]string{
		Person: "person", ManagerAgent: "agent", Kind(0): "", Kind(3): "",
		OIDC: "oidc", LocalSocket: "local-socket", AgentToken: "agent-token", Method(0): "", Method(4): "",
	} {
		if got := v.String(); got != want {
			t.Errorf("%#v.String() = %q, want %q", v, got, want)
		}
	}
}
