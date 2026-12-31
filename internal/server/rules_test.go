package server

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/agentsession"
	"github.com/marcelomatao/dispatchyard/internal/blocker"
	blockeranswer "github.com/marcelomatao/dispatchyard/internal/blocker/answer"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/identity/role"
	"github.com/marcelomatao/dispatchyard/internal/rules"
	"github.com/marcelomatao/dispatchyard/internal/store/memory"
)

// A new blocker that a rule covers is answered as it is raised and nobody is
// told of it; any other goes to Raised; and the sweeper answers one that
// waited when its rule was confirmed.
func TestSessionsAnswerFromTheRules(t *testing.T) {
	const acme eventlog.CustomerID = "acme"
	clock := &lockedClock{now: time.Date(2026, 12, 26, 9, 0, 0, 0, time.UTC)}
	signer, err := blockeranswer.NewSigner(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	var told []string
	ticks := make(chan time.Time)
	a := AgentSessions{Store: memory.New(), Clock: clock.Now, Keys: testKeys(t), Signer: signer, Ticks: ticks,
		Raised: func(_ context.Context, b blocker.Blocker) { told = append(told, b.ID) }}
	ctx := t.Context()
	s, err := agentsession.New(a.Store, agentsession.Options{Clock: clock.Now}).
		Register(ctx, agentsession.Agent{Customer: acme, Name: "build-bot", Owner: "ops"}, "")
	if err != nil {
		t.Fatal(err)
	}
	blockers := blocker.NewService(a.Store, a.Keys, blocker.Options{Clock: clock.Now, Raised: a.mcpOptions("test", nil).Raised})
	raise := func(question, repo string) string {
		t.Helper()
		kind := "retry-flaky-test"
		r, err := blockers.Raise(ctx, blocker.Caller{Agent: "build-bot", Customer: acme}, blocker.Input{
			SessionID: s.ID, Question: question, Options: []string{"retry", "stop"}, HoldsUp: "the merge", Level: "A",
			Kind: &kind, Repo: &repo})
		if err != nil {
			t.Fatal(err)
		}
		return r.ID
	}
	answers := blockeranswer.NewService(a.Store, a.Keys, signer, blockeranswer.ServiceOptions{Clock: clock.Now})
	byRule := func(id string) bool {
		rec, err := answers.Recorded(ctx, acme, id)
		return err == nil && rec.Answer.By.Kind == blockeranswer.Rule && rec.Answer.Option == "retry"
	}
	confirm := func(repo string) {
		t.Helper()
		ana := role.NewIdentity("ana", role.LevelD, role.Operator).WithSignIn(role.SignIn{
			Method: role.SignInOIDC, Issuer: "https://id.example.test", Subject: "ana", At: clock.Now()})
		rs := rules.NewService(a.Store, a.Keys, rules.Options{Clock: clock.Now})
		if _, err := rs.Propose(ctx, ana, acme, []rules.Rule{{Kind: "retry-flaky-test", Repo: repo,
			Options: []string{"retry", "stop"}, Answer: "retry"}}); err != nil {
			t.Fatal(err)
		}
		all, err := rs.List(ctx, acme)
		if err != nil {
			t.Fatal(err)
		}
		if err := rs.Confirm(ctx, ana, acme, all[len(all)-1].ID, 1); err != nil {
			t.Fatal(err)
		}
	}

	waited := raise("Run X again?", "acme/shop")
	confirm("acme/shop")
	now := raise("Run Y again?", "acme/shop")
	other := raise("Run Z again?", "acme/site")
	if !byRule(now) || byRule(waited) || byRule(other) {
		t.Errorf("answered by the rule: the new one %v, the one that waited %v, another repository's %v",
			byRule(now), byRule(waited), byRule(other))
	}
	if len(told) != 2 || told[0] != waited || told[1] != other {
		t.Errorf("told of %v, want %v: the two no rule answered", told, []string{waited, other})
	}

	stop := a.startSweeper(ctx, []eventlog.CustomerID{acme}, nil)
	defer stop()
	head, err := a.Store.Head(ctx, acme)
	if err != nil {
		t.Fatal(err)
	}
	ticks <- clock.Now()
	wait, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := a.Store.Wait(wait, acme, head.Seq); err != nil {
		t.Fatalf("no event after the sweep: %v", err)
	}
	if !byRule(waited) || byRule(other) {
		t.Errorf("after the sweep: the one that waited %v, another repository's %v", byRule(waited), byRule(other))
	}
}

// Without keys, a signer or a log no rule answers, and Raised still hears of
// every blocker.
func TestSessionsWithNoSignerHaveNoRules(t *testing.T) {
	signer, err := blockeranswer.NewSigner(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	for name, a := range map[string]AgentSessions{
		"no signer": {Store: memory.New(), Keys: testKeys(t)},
		"no keys":   {Store: memory.New(), Signer: signer},
		"no log":    {Keys: testKeys(t), Signer: signer},
	} {
		told := 0
		a.Raised = func(context.Context, blocker.Blocker) { told++ }
		a.mcpOptions("test", nil).Raised(t.Context(), blocker.Blocker{ID: "blk_1", Customer: "acme", Level: blocker.LevelA})
		if a.ruleAnswers() != nil || told != 1 {
			t.Errorf("%s: rules %v, told %d times", name, a.ruleAnswers(), told)
		}
	}
}

// The sweeper proposes a rule from people's repeated answers, and it waits
// for a person.
func TestSweeperProposesRules(t *testing.T) {
	const acme eventlog.CustomerID = "acme"
	clock := &lockedClock{now: time.Date(2026, 12, 26, 9, 0, 0, 0, time.UTC)}
	signer, err := blockeranswer.NewSigner(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	ticks := make(chan time.Time)
	a := AgentSessions{Store: memory.New(), Clock: clock.Now, Keys: testKeys(t), Signer: signer, Ticks: ticks}
	ctx := t.Context()
	s, err := agentsession.New(a.Store, agentsession.Options{Clock: clock.Now}).
		Register(ctx, agentsession.Agent{Customer: acme, Name: "build-bot"}, "")
	if err != nil {
		t.Fatal(err)
	}
	blockers := blocker.NewService(a.Store, a.Keys, blocker.Options{Clock: clock.Now})
	answers := blockeranswer.NewService(a.Store, a.Keys, signer, blockeranswer.ServiceOptions{Clock: clock.Now})
	kind, repo := "retry-flaky-test", "acme/shop"
	for i := range rules.AnswersToPropose {
		r, err := blockers.Raise(ctx, blocker.Caller{Agent: "build-bot", Customer: acme}, blocker.Input{
			SessionID: s.ID, Question: fmt.Sprintf("Run test %d again?", i), Options: []string{"retry", "stop"},
			HoldsUp: "the merge", Level: "A", Kind: &kind, Repo: &repo})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := answers.Answer(ctx, blockeranswer.Given{Customer: acme, BlockerID: r.ID, Option: "retry",
			By:     blockeranswer.PersonAnswerer(role.NewIdentity("ana", role.LevelD, role.Operator), "https://id.example.test", "ana"),
			SignIn: blockeranswer.SignIn{Method: blockeranswer.OIDC, At: clock.Now()}}); err != nil {
			t.Fatal(err)
		}
	}
	head, err := a.Store.Head(ctx, acme)
	if err != nil {
		t.Fatal(err)
	}
	stop := a.startSweeper(ctx, []eventlog.CustomerID{acme}, nil)
	defer stop()
	ticks <- clock.Now()
	wait, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := a.Store.Wait(wait, acme, head.Seq); err != nil {
		t.Fatalf("no event after the sweep: %v", err)
	}
	all, err := rules.NewService(a.Store, a.Keys, rules.Options{Clock: clock.Now}).List(ctx, acme)
	if err != nil || len(all) != 1 || all[0].Waiting == nil || all[0].InForce != nil ||
		len(all[0].Waiting.Answers) != rules.AnswersToPropose {
		t.Errorf("List = %+v, %v; want one rule waiting", all, err)
	}
}
