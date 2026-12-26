//go:build integration && linux

package cli

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/agentsession"
	"github.com/marcelomatao/dispatchyard/internal/blocker"
	"github.com/marcelomatao/dispatchyard/internal/blocker/answer"
	"github.com/marcelomatao/dispatchyard/internal/identity/role"
	"github.com/marcelomatao/dispatchyard/internal/plugins/contract"
	"github.com/marcelomatao/dispatchyard/internal/plugins/plugintest"
	"github.com/marcelomatao/dispatchyard/internal/rules"
	"github.com/marcelomatao/dispatchyard/internal/server"
)

const onlyBuildBot = `[{"agent":"build-bot","kind":"retry-flaky-test","option":"retry"}]`

func policyPlugin(t *testing.T) string {
	t.Helper()
	file, a := plugintest.Install(t, "github.com/marcelomatao/dispatchyard/internal/plugins/plugintest/policyplugin", "toy",
		[]byte(`{"name":"toy","kind":"policy","version":"0.1.0"}`), nil)
	contract.Policy(t, plugintest.Start(t, a).Conn, contract.PolicyTexts{OnlyBuildBot: onlyBuildBot,
		Both: `[{"option":"*"}]`, Foreign: `[{"option":"launch"}]`, Broken: `[{`})
	return file
}

// A running broker answers a blocker by the policy of a rule, through a
// policy plugin that its settings name, and leaves another agent's to people.
func TestIntegrationABrokerAnswersByAPolicy(t *testing.T) {
	file := policyPlugin(t)
	data := filepath.Join(t.TempDir(), "data")
	store, err := openLocalLog(t.Context(), data)
	if err != nil {
		t.Fatal(err)
	}
	keys, err := openLocalKeys(data)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := openLocalAnswerKey(data)
	if err != nil {
		t.Fatal(err)
	}
	ticks := make(chan time.Time)
	sessions := server.AgentSessions{Store: store, Keys: keys, Signer: signer, Ticks: ticks}
	at := pluginPlace{file: file, dir: plugintest.Dir(t), sandbox: testSandbox()}
	if _, err := openPolicies(t.Context(), at, map[string]string{"toy": "toy", "x": "absent"}, &server.AgentSessions{}, nil); err == nil {
		t.Error("a plugin that is not approved was started")
	}
	stop, err := openPolicies(t.Context(), at, map[string]string{"toy": "toy", "also-toy": "toy"}, &sessions, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stop)
	put := rules.NewService(store, keys, rules.Options{Policies: sessions.Policies})
	person := role.NewIdentity("bob@example.test", role.LevelA, role.Operator).WithSignIn(role.SignIn{
		Method: role.SignInOIDC, Issuer: "https://id.example.test", Subject: "bob", At: time.Now()})
	r := rules.Rule{Kind: "retry-flaky-test", Repo: "acme/shop", Options: []string{"retry", "stop"}, Policy: &rules.Policy{Language: "toy", Text: onlyBuildBot}}
	if _, err := put.Propose(t.Context(), person, "acme", []rules.Rule{r}); err != nil {
		t.Fatal(err)
	}
	waiting, err := put.List(t.Context(), "acme")
	if err != nil || len(waiting) != 1 {
		t.Fatalf("rules %+v, %v", waiting, err)
	}
	if err := put.Confirm(t.Context(), person, "acme", waiting[0].ID, 1); err != nil {
		t.Fatal(err)
	}
	b := startTestCluster(t, sessions)
	closeAfter(t, b, func() { _ = store.Close() })
	raise := func(agent string) blocker.Raised {
		s, err := agentsession.New(store, agentsession.Options{}).Register(t.Context(), agentsession.Agent{Customer: "acme", Name: agent}, "")
		if err != nil {
			t.Fatal(err)
		}
		bl, err := blocker.NewService(store, keys, blocker.Options{}).Raise(t.Context(), blocker.Caller{Customer: "acme", Agent: agent},
			blocker.Input{SessionID: s.ID, Level: "A", Kind: &r.Kind, Repo: &r.Repo, Question: "Run it again?", HoldsUp: "the merge", Options: r.Options,
				Evidence: []blocker.EvidenceInput{{SeenAt: time.Now().UTC().Format(time.RFC3339), Text: "it failed once"}}})
		if err != nil {
			t.Fatal(err)
		}
		return bl
	}
	theirs, ours := raise("other-bot"), raise("build-bot")
	ticks <- time.Now()
	ticks <- time.Now() // taken once the sweep of the first has ended
	blockers := answer.NewService(store, keys, nil, answer.ServiceOptions{})
	if st, err := blockers.Wait(t.Context(), blocker.Caller{Customer: "acme", Agent: "build-bot"}, ours.ID, time.Second); err != nil ||
		st.Answer.Option != "retry" || st.Answer.By.Kind != answer.Rule {
		t.Errorf("the agent the policy names got %+v, %v", st, err)
	}
	if st, err := blockers.Wait(t.Context(), blocker.Caller{Customer: "acme", Agent: "other-bot"}, theirs.ID, time.Millisecond); err != nil || st.Answer.Option != "" {
		t.Errorf("another agent got %+v, %v", st, err)
	}
}
