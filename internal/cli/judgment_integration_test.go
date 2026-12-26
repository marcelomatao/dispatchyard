//go:build integration && linux

package cli

import (
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/agentsession"
	"github.com/marcelomatao/dispatchyard/internal/blocker"
	"github.com/marcelomatao/dispatchyard/internal/blocker/answer"
	"github.com/marcelomatao/dispatchyard/internal/judgment"
	"github.com/marcelomatao/dispatchyard/internal/plugins/modelaccount"
	"github.com/marcelomatao/dispatchyard/internal/plugins/modelaccount/fakes"
	"github.com/marcelomatao/dispatchyard/internal/plugins/plugintest"
	"github.com/marcelomatao/dispatchyard/internal/server"
)

// A running broker answers a blocker through the judgment agent in its cage,
// and the model through the plugin: the small one first, then the better one
// about what is left.
func TestIntegrationABrokerJudgesABlocker(t *testing.T) {
	f := fakes.New(t)
	f.Answers(func(r fakes.Request) fakes.Answer {
		if r.Model == "claude-small" {
			return fakes.Answer{Text: `{"answers":[{"n":1,"option":0,"sure":false,"reason":"?"}]}`}
		}
		return fakes.Answer{Text: `{"answers":[{"n":1,"option":2,"sure":true,"reason":"It is easy to undo."}]}`}
	})
	file, _ := plugintest.Install(t, "github.com/marcelomatao/dispatchyard/cmd/dispatchyard-model-accounts",
		"dispatchyard-model-accounts", modelaccount.Manifest, f.Grants())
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
	sessions := server.AgentSessions{Store: store, Keys: keys, Signer: signer,
		Judgment: &server.Judgment{Small: judgment.Model{Account: "claude", Name: "claude-small"},
			Top: judgment.Model{Account: "claude", Name: "claude-large"}, Agent: judgment.Command(os.Args[0], "judgment", "agent"), Ticks: ticks}}
	stop, err := openModelAccounts(t.Context(), pluginPlace{file: file, dir: plugintest.Dir(t), sandbox: testSandbox()},
		"model-accounts", &sessions, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stop)
	b := startTestClusterWith(t, sessions, server.Checkpoints{}, func(c *server.ClusterConfig) {
		c.Logger = slog.New(slog.NewTextHandler(t.Output(), nil))
	})
	closeAfter(t, b, func() { _ = store.Close() })

	s, err := agentsession.New(store, agentsession.Options{}).Register(t.Context(), agentsession.Agent{Customer: "acme", Name: "bot"}, "")
	if err != nil {
		t.Fatal(err)
	}
	r, err := blocker.NewService(store, keys, blocker.Options{}).Raise(t.Context(), blocker.Caller{Customer: "acme", Agent: "bot"},
		blocker.Input{SessionID: s.ID, Level: "B", Question: "Which cache?", HoldsUp: "the build", Options: []string{"redis", "memory"},
			Evidence: []blocker.EvidenceInput{{SeenAt: time.Now().UTC().Format(time.RFC3339), Text: "both work"}}})
	if err != nil {
		t.Fatal(err)
	}
	blockers := answer.NewService(store, keys, nil, answer.ServiceOptions{})
	// Each customer of the broker is judged by itself, on ticks they share.
	judged := make(chan struct{})
	defer close(judged)
	go func() {
		for {
			select {
			case <-judged:
				return
			case ticks <- time.Now():
				time.Sleep(20 * time.Millisecond)
			}
		}
	}()
	st, err := blockers.Wait(t.Context(), blocker.Caller{Customer: "acme", Agent: "bot"}, r.ID, 20*time.Second)
	if err != nil || st.Answer.Option == "" {
		t.Fatalf("no answer: %+v, %v", st, err)
	}
	if got := st.Answer; got.Option != "memory" || got.By.Kind != answer.Judgment || got.SignIn.Method != answer.CheckedProposal {
		t.Errorf("answered %+v", got)
	}
	var asked []string
	for _, r := range f.Seen() {
		if r.Model != "" {
			asked = append(asked, r.Model)
		}
	}
	if !slices.Equal(asked, []string{"claude-small", "claude-large"}) {
		t.Errorf("asked %v", asked)
	}
}
