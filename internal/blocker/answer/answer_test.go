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

// mayAnswer is role.MayAnswer for an operator holding the answerer's level,
// within the levels the answerer's kind may answer (KindMayAnswer).
func TestMayAnswer(t *testing.T) {
	for _, k := range []Kind{Person, ManagerAgent, Rule, Judgment} {
		for upTo := blocker.Level(0); upTo <= blocker.LevelD; upTo++ {
			a := Answerer{Kind: k, Name: "a", MaxLevel: upTo}
			for l := blocker.LevelA; l <= blocker.LevelD; l++ {
				want := upTo != 0 && l <= upTo && upTo <= ceiling(k) && KindMayAnswer(k, l)
				if got := a.mayAnswer(l); got != want {
					t.Errorf("%s up to %s: mayAnswer(%s) = %v, want %v", k, upTo, l, got, want)
				}
			}
			if a.mayAnswer(0) || a.mayAnswer(blocker.LevelD+1) {
				t.Errorf("%s up to %s: an invalid level may be answered", k, upTo)
			}
		}
	}
	if (Answerer{Name: "a", MaxLevel: blocker.LevelD}).mayAnswer(blocker.LevelA) {
		t.Error("an answerer of no kind may answer")
	}
	agent := Answerer{Kind: ManagerAgent, Name: "a", MaxLevel: blocker.LevelC}
	for l, want := range map[blocker.Level]bool{
		blocker.LevelA: false, blocker.LevelB: false, blocker.LevelC: true, blocker.LevelD: false,
	} {
		if agent.mayAnswer(l) != want {
			t.Errorf("a manager agent delegated C: mayAnswer(%s) = %v", l, !want)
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
		Person: "person", ManagerAgent: "agent", Rule: "rule", Judgment: "judgment", Kind(0): "", Kind(5): "",
		OIDC: "oidc", LocalSocket: "local-socket", AgentToken: "agent-token", ConfirmedRule: "confirmed-rule",
		CheckedProposal: "checked-proposal", Method(0): "", Method(6): "",
	} {
		if got := v.String(); got != want {
			t.Errorf("%#v.String() = %q, want %q", v, got, want)
		}
	}
}
