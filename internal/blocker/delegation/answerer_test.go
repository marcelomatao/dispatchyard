package delegation_test

import (
	"crypto/sha256"
	"errors"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/blocker"
	"github.com/marcelomatao/dispatchyard/internal/blocker/answer"
	"github.com/marcelomatao/dispatchyard/internal/blocker/delegation"
)

const (
	tokenIssuer = "https://auth.example.com"
	tokenClient = "client-release-manager"
)

func testSigner(t *testing.T) (*answer.Signer, *answer.Keys) {
	t.Helper()
	seed := sha256.Sum256([]byte("delegation test key"))
	s, err := answer.NewSigner(seed[:])
	if err != nil {
		t.Fatal(err)
	}
	keys, err := answer.NewKeys(s.PublicKey())
	if err != nil {
		t.Fatal(err)
	}
	return s, keys
}

// blockerAt is agent's blocker of acme at level l, raised an hour ago.
func blockerAt(agent string, l blocker.Level) blocker.Blocker {
	return blocker.Blocker{
		ID: "blk_1", Customer: "acme", Agent: agent, SessionID: "s1", Level: l,
		RaisedAt: now.Add(-time.Hour), Deadline: now.Add(time.Hour),
		Question: "Deploy to staging?", Options: []string{"yes", "no"}, HoldsUp: "the release",
	}
}

// agentRequest asks to sign the manager's answer to b under d.
func agentRequest(d delegation.Delegation, b blocker.Blocker) answer.Request {
	return answer.Request{
		Blocker: b, Option: "yes", By: d.Answerer(tokenIssuer, tokenClient),
		SignIn: answer.SignIn{Method: answer.AgentToken, At: now.Add(-time.Minute)},
	}
}

func TestDelegationAnswererIsTheManagerAgentAtTheDelegatedLevel(t *testing.T) {
	s, _, _ := newService(t)
	d, err := s.Delegate(t.Context(), admin, stagingRequest())
	if err != nil {
		t.Fatal(err)
	}
	got := d.Answerer(tokenIssuer, tokenClient)
	want := answer.Answerer{Kind: answer.ManagerAgent, Name: "release-manager", Issuer: tokenIssuer,
		Subject: tokenClient, MaxLevel: blocker.LevelC}
	if got != want {
		t.Errorf("Answerer = %+v, want %+v", got, want)
	}
}

// A manager agent's answer under its delegation is signed and verifies at
// level C, and is refused at every other level, even under a delegation
// that claims more.
func TestAnAnswerUnderADelegationKeepsTheLimits(t *testing.T) {
	signer, keys := testSigner(t)
	s, _, _ := newService(t)
	d, err := s.Delegate(t.Context(), admin, stagingRequest())
	if err != nil {
		t.Fatal(err)
	}
	b := blockerAt("deployer", blocker.LevelC)
	if _, ok, err := s.MayAnswer(t.Context(), manager, b); err != nil || !ok {
		t.Fatalf("MayAnswer = %v, %v", ok, err)
	}
	a, err := signer.Sign(agentRequest(d, b), now)
	if err != nil {
		t.Fatal(err)
	}
	if err := answer.Verify(a, b, now, keys); err != nil {
		t.Errorf("Verify: %v", err)
	}
	claimingD := d
	claimingD.MaxLevel = blocker.LevelD
	tests := []struct {
		name string
		d    delegation.Delegation
		l    blocker.Level
	}{
		{"level D", d, blocker.LevelD},
		{"level B", d, blocker.LevelB},
		{"level A", d, blocker.LevelA},
		{"a delegation claiming D, at D", claimingD, blocker.LevelD},
		{"a delegation claiming D, at C", claimingD, blocker.LevelC},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := signer.Sign(agentRequest(tc.d, blockerAt("deployer", tc.l)), now); !errors.Is(err, answer.ErrNotAllowed) {
				t.Errorf("Sign: %v, want ErrNotAllowed", err)
			}
		})
	}
}
