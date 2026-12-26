package answer

import (
	"errors"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/blocker"
	"github.com/marcelomatao/dispatchyard/internal/identity/role"
)

// TestKindMayAnswerIsFixed is the whole table of who may answer each level.
// It changes only with the code.
func TestKindMayAnswerIsFixed(t *testing.T) {
	type row struct{ a, b, c, d bool }
	want := map[Kind]row{
		Person:       {a: true, b: true, c: true, d: true},
		ManagerAgent: {c: true},
		Rule:         {a: true},
		Judgment:     {a: true, b: true},
		Kind(0):      {},
		Kind(5):      {},
	}
	for k, w := range want {
		got := row{
			KindMayAnswer(k, blocker.LevelA), KindMayAnswer(k, blocker.LevelB),
			KindMayAnswer(k, blocker.LevelC), KindMayAnswer(k, blocker.LevelD),
		}
		if got != w {
			t.Errorf("kind %d: A, B, C, D = %+v, want %+v", k, got, w)
		}
		for _, l := range []blocker.Level{0, blocker.LevelD + 1, 255} {
			if KindMayAnswer(k, l) {
				t.Errorf("kind %d may answer invalid level %d", k, l)
			}
		}
	}
}

// agentAnswerer is a manager agent that may answer up to upTo.
func agentAnswerer(upTo blocker.Level) Answerer {
	return Answerer{Kind: ManagerAgent, Name: "release-manager", Issuer: "https://auth.example.com",
		Subject: "client-release-manager", MaxLevel: upTo}
}

// ruleAnswerer and modelAnswerer are a rule and the judgment agent that claim
// upTo as their highest level.
func ruleAnswerer(upTo blocker.Level) Answerer {
	return Answerer{Kind: Rule, Name: "rule rul_1, version 1", Issuer: BrokerIssuer, Subject: "rul_1/1", MaxLevel: upTo}
}

func modelAnswerer(upTo blocker.Level) Answerer {
	return Answerer{Kind: Judgment, Name: "judgment agent", Issuer: BrokerIssuer, Subject: "m", MaxLevel: upTo}
}

func personOf(id role.Identity) Answerer {
	return PersonAnswerer(id, "https://id.example.com", "user-123")
}

func atLevel(l blocker.Level) blocker.Blocker {
	b := testBlocker()
	b.Level = l
	return b
}

// TestNoWayToAnswerAboveTheAllowedLevel tries every way to answer above the
// level allowed, through Sign, and through Verify for an answer a broker
// with a bug, or a thief of its key, signed all the same.
func TestNoWayToAnswerAboveTheAllowedLevel(t *testing.T) {
	tests := []struct {
		name    string
		by      Answerer
		blocker blocker.Blocker
	}{
		{"a manager agent claiming D, at D", agentAnswerer(blocker.LevelD), atLevel(blocker.LevelD)},
		{"a manager agent claiming D, at C", agentAnswerer(blocker.LevelD), atLevel(blocker.LevelC)},
		{"a manager agent delegated C, at D", agentAnswerer(blocker.LevelC), atLevel(blocker.LevelD)},
		{"a manager agent delegated C, at B", agentAnswerer(blocker.LevelC), atLevel(blocker.LevelB)},
		{"a manager agent delegated C, at A", agentAnswerer(blocker.LevelC), atLevel(blocker.LevelA)},
		{"a manager agent claiming B, at B", agentAnswerer(blocker.LevelB), atLevel(blocker.LevelB)},
		{"a manager agent claiming A, at A", agentAnswerer(blocker.LevelA), atLevel(blocker.LevelA)},
		{"a manager agent with no level, at C", agentAnswerer(0), atLevel(blocker.LevelC)},
		{"a rule, at B", ruleAnswerer(blocker.LevelA), atLevel(blocker.LevelB)},
		{"a rule, at D", ruleAnswerer(blocker.LevelA), atLevel(blocker.LevelD)},
		{"a rule claiming B, at B", ruleAnswerer(blocker.LevelB), atLevel(blocker.LevelB)},
		{"a rule claiming B, at A", ruleAnswerer(blocker.LevelB), atLevel(blocker.LevelA)},
		{"a rule claiming D, at D", ruleAnswerer(blocker.LevelD), atLevel(blocker.LevelD)},
		{"a rule with no level, at A", ruleAnswerer(0), atLevel(blocker.LevelA)},
		{"the judgment agent, at C", modelAnswerer(blocker.LevelB), atLevel(blocker.LevelC)},
		{"the judgment agent, at D", modelAnswerer(blocker.LevelB), atLevel(blocker.LevelD)},
		{"the judgment agent claiming C, at C", modelAnswerer(blocker.LevelC), atLevel(blocker.LevelC)},
		{"the judgment agent claiming D, at B", modelAnswerer(blocker.LevelD), atLevel(blocker.LevelB)},
		{"an admin, at C", personOf(role.NewIdentity("root@example.com", 0, role.Admin)), atLevel(blocker.LevelC)},
		{"an admin who is an operator up to D, at D",
			personOf(role.NewIdentity("root@example.com", role.LevelD, role.Admin, role.Operator)), atLevel(blocker.LevelD)},
		{"an admin who is an operator up to D, at A",
			personOf(role.NewIdentity("root@example.com", role.LevelD, role.Admin, role.Operator)), atLevel(blocker.LevelA)},
		{"an operator up to C, at D", personOf(role.NewIdentity("op@example.com", role.LevelC, role.Operator)), atLevel(blocker.LevelD)},
		{"an operator up to B, at C", personOf(role.NewIdentity("op@example.com", role.LevelB, role.Operator)), atLevel(blocker.LevelC)},
		{"an operator up to A, at B", personOf(role.NewIdentity("op@example.com", role.LevelA, role.Operator)), atLevel(blocker.LevelB)},
		{"a viewer, at A", personOf(role.NewIdentity("v@example.com", 0, role.Viewer)), atLevel(blocker.LevelA)},
		{"an auditor, at A", personOf(role.NewIdentity("au@example.com", 0, role.Auditor)), atLevel(blocker.LevelA)},
	}
	s := testSigner(t)
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			req := testRequest()
			req.Blocker, req.By = tc.blocker, tc.by
			if m := map[Kind]Method{ManagerAgent: AgentToken, Rule: ConfirmedRule, Judgment: CheckedProposal}[tc.by.Kind]; m != 0 {
				req.SignIn.Method = m
			}
			if _, err := s.Sign(req, testNow); !errors.Is(err, ErrNotAllowed) {
				t.Errorf("Sign: %v, want ErrNotAllowed", err)
			}
			a := Answer{
				BlockerID: tc.blocker.ID, Customer: tc.blocker.Customer, Fingerprint: FingerprintOf(tc.blocker),
				Level: tc.blocker.Level, Option: "yes", By: tc.by, SignIn: req.SignIn,
				AnsweredAt: testNow, ExpiresAt: testNow.Add(time.Hour),
			}
			if err := Verify(resign(s, a), tc.blocker, testNow, testKeys(t)); !errors.Is(err, ErrNotAllowed) {
				t.Errorf("Verify of the same answer signed: %v, want ErrNotAllowed", err)
			}
		})
	}
}

// An answer the broker signed within the limits is useless above them: its
// token's answerer cannot be rewritten, and it does not hold for a blocker
// at another level.
func TestAGoodAnswerCannotBeMovedAboveItsLevel(t *testing.T) {
	s := testSigner(t)
	req := testRequest()
	req.By, req.SignIn.Method = agentAnswerer(blocker.LevelC), AgentToken
	good := mustSign(t, s, req, testNow)
	keys := testKeys(t)
	if err := Verify(good, testBlocker(), testNow, keys); err != nil {
		t.Fatalf("the good answer: %v", err)
	}
	tampered := func(change func(*Answer)) Answer {
		a := good
		change(&a)
		parsed, err := ParseWire(a.Wire())
		if err != nil {
			t.Fatal(err)
		}
		return parsed
	}
	tests := []struct {
		name    string
		answer  Answer
		blocker blocker.Blocker
		want    error
	}{
		{"the token's answerer made a person", tampered(func(a *Answer) {
			a.By.Kind, a.SignIn.Method = Person, OIDC
		}), testBlocker(), ErrBadSignature},
		{"the token's level raised to D", tampered(func(a *Answer) { a.By.MaxLevel = blocker.LevelD }),
			testBlocker(), ErrBadSignature},
		{"made a person up to D, at a D blocker", tampered(func(a *Answer) {
			a.By.Kind, a.By.MaxLevel, a.SignIn.Method = Person, blocker.LevelD, OIDC
			a.Level, a.Fingerprint = blocker.LevelD, FingerprintOf(atLevel(blocker.LevelD))
		}), atLevel(blocker.LevelD), ErrBadSignature},
		{"signed for C, presented for D", good, atLevel(blocker.LevelD), ErrChangedBlocker},
		{"signed for C, its level rewritten to D", tampered(func(a *Answer) {
			a.Level, a.Fingerprint = blocker.LevelD, FingerprintOf(atLevel(blocker.LevelD))
		}), atLevel(blocker.LevelD), ErrBadSignature},
		{"signed for C, presented for B", good, atLevel(blocker.LevelB), ErrChangedBlocker},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if err := Verify(tc.answer, tc.blocker, testNow, keys); !errors.Is(err, tc.want) {
				t.Errorf("Verify: %v, want %v", err, tc.want)
			}
		})
	}
}
