//go:build integration && linux

package cli

import (
	"encoding/json"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/blocker/answer"
	"github.com/marcelomatao/dispatchyard/internal/identity/role"
	"github.com/marcelomatao/dispatchyard/internal/plugins/a2a"
	"github.com/marcelomatao/dispatchyard/internal/plugins/a2a/fakes"
	"github.com/marcelomatao/dispatchyard/internal/plugins/plugintest"
	"github.com/marcelomatao/dispatchyard/internal/server"
	"github.com/marcelomatao/dispatchyard/sdk/go/verify"
)

// An A2A agent waits for input; a running broker raises that as its blocker
// through the A2A plugin, a person answers, and the agent gets an answer that
// it can check with nothing but the broker's public key.
func TestIntegrationAnA2AAgentGetsASignedAnswer(t *testing.T) {
	planner := &fakes.Agent{Token: "tok-1"}
	srv := httptest.NewServer(planner)
	t.Cleanup(srv.Close)
	file, _ := plugintest.Install(t, "github.com/marcelomatao/dispatchyard/cmd/dispatchyard-a2a", "dispatchyard-a2a", a2a.Manifest,
		map[string]string{"agents": "acme/planner=" + srv.URL, "tokens": "acme/planner=tok-1", "servers": srv.Listener.Addr().String()})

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
	sessions := server.AgentSessions{Store: store, Keys: keys, Signer: signer}
	at := pluginPlace{file: file, dir: plugintest.Dir(t), sandbox: testSandbox()}
	if _, err := openSpeakers(t.Context(), at, map[string]map[string]bool{"absent": {"acme/planner": true}}, &server.AgentSessions{}, nil); err == nil {
		t.Error("a plugin that is not approved was started")
	}
	stop, err := openSpeakers(t.Context(), at, map[string]map[string]bool{"a2a": {"acme/planner": true}}, &sessions, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stop)
	b := startTestCluster(t, sessions)
	closeAfter(t, b, func() { _ = store.Close() })

	id := planner.Ask(map[string]any{"text": "Which region?"}, map[string]any{"mediaType": a2a.QuestionType,
		"data": map[string]any{"options": []string{"eu", "us"}, "holds_up": "the rollout"}})
	answers := answer.NewService(store, keys, signer, answer.ServiceOptions{})
	raised := ""
	within(t, "the question is a blocker", func() bool {
		all, err := answers.Blockers(t.Context(), "acme")
		if err != nil {
			t.Fatal(err)
		}
		if len(all) == 1 {
			raised = all[0].ID
		}
		return len(all) == 1
	})
	by := answer.PersonAnswerer(role.NewIdentity("ana", role.LevelD, role.Operator), "https://id.example.test", "ana")
	if _, err := answers.Answer(t.Context(), answer.Given{Customer: "acme", BlockerID: raised, Option: "eu", By: by,
		SignIn: answer.SignIn{Method: answer.OIDC, At: time.Now()}}); err != nil {
		t.Fatal(err)
	}
	within(t, "the agent has its answer", func() bool { return len(planner.Sent()) == 1 })

	got := planner.Sent()[0]
	var signed struct {
		BlockerID string         `json:"blocker_id"`
		Answer    verify.Answer  `json:"answer"`
		Blocker   verify.Blocker `json:"blocker"`
	}
	if err := json.Unmarshal(got.Data, &signed); err != nil || got.TaskID != id || got.Text != "eu" || got.DataType != a2a.AnswerType {
		t.Fatalf("the agent got %+v, %v", got, err)
	}
	pub := signer.PublicKey()
	trusted, err := verify.NewKeys(verify.Key{ID: pub.ID, PublicKey: pub.Key})
	if err != nil {
		t.Fatal(err)
	}
	if v, err := verify.Check(signed.BlockerID, signed.Blocker, signed.Answer, time.Now(), trusted); err != nil || v.Option != "eu" || signed.Blocker.Question != "Which region?" {
		t.Errorf("the agent's check of its answer: %+v, %v", v, err)
	}
}

// within waits for ok, for as long as the broker may take to ask its plugins.
func within(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(30 * time.Second); !ok(); time.Sleep(50 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("not yet: %s", what)
		}
	}
}
