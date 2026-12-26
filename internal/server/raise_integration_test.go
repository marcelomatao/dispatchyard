//go:build integration

package server

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/marcelomatao/dispatchyard/internal/blocker"
	blockeranswer "github.com/marcelomatao/dispatchyard/internal/blocker/answer"
	"github.com/marcelomatao/dispatchyard/internal/identity/role"
	"github.com/marcelomatao/dispatchyard/internal/rules"
	"github.com/marcelomatao/dispatchyard/internal/sealing"
	"github.com/marcelomatao/dispatchyard/internal/store/memory"
	mcptransport "github.com/marcelomatao/dispatchyard/internal/transport/mcp"
	"github.com/marcelomatao/dispatchyard/sdk/go/verify"
)

// A local-mode server given keys serves raise_blocker: an agent on the MCP
// socket registers and raises a blocker, which lands in the local log
// sealed with those keys.
func TestIntegrationLocalServerRecordsABlocker(t *testing.T) {
	store := memory.New()
	master, err := sealing.GenerateMasterKey(filepath.Join(t.TempDir(), "master.key"))
	if err != nil {
		t.Fatal(err)
	}
	keys := sealing.NewKeyring(master, sealing.NewMemoryKeyStore())
	clock := &fakeClock{now: time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)}
	sock := filepath.Join(t.TempDir(), "run", "mcp.sock")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	ready, result := make(chan Addrs, 1), make(chan error, 1)
	go func() {
		result <- Run(ctx, Config{
			GRPCAddr: "127.0.0.1:0", HTTPAddr: "127.0.0.1:0", MCPSocketPath: sock,
			Authenticator: refuseAll{}, Version: "test",
			Logger:   slog.New(slog.NewJSONHandler(io.Discard, nil)),
			Sessions: AgentSessions{Store: store, Clock: clock.Now, Keys: keys},
			Ready:    func(a Addrs) { ready <- a },
		})
	}()
	select {
	case <-ready:
	case err := <-result:
		t.Fatalf("Run returned before ready: %v", err)
	}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test-agent", Version: "test"}, nil).
		Connect(t.Context(), &mcp.StreamableClientTransport{
			Endpoint: "http://localhost/mcp", HTTPClient: unixClient(sock),
		}, nil)
	if err != nil {
		t.Fatal(err)
	}
	id := registerOver(t, cs)
	res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "raise_blocker", Arguments: map[string]any{
		"session_id": id, "question": "Ship the release?", "holds_up": "the release", "level": "D",
	}})
	if err != nil || res.IsError {
		t.Fatalf("raise_blocker = (%+v, %v)", res, err)
	}
	b, err := json.Marshal(res.StructuredContent)
	if err != nil {
		t.Fatal(err)
	}
	var out struct {
		BlockerID string `json:"blocker_id"`
	}
	if err := json.Unmarshal(b, &out); err != nil || out.BlockerID == "" {
		t.Fatalf("raise_blocker's result %s: %v", b, err)
	}
	e := waitForEvent(t, store, mcptransport.LocalCustomer, 2)
	if e.Type != blocker.RaisedType || e.Subject != out.BlockerID {
		t.Fatalf("event 2: %s of %s, want the blocker %s", e.Type, e.Subject, out.BlockerID)
	}
	got, err := blocker.Open(t.Context(), keys, mcptransport.LocalCustomer, e)
	if err != nil || got.Question != "Ship the release?" {
		t.Errorf("read back %+v, %v", got, err)
	}
	_ = cs.Close()
	cancel()
	if err := <-result; err != nil {
		t.Errorf("Run: %v", err)
	}
}

// An agent on the MCP socket raises a blocker of the kind a confirmed rule
// covers, and the same call that waits for a person's answer gives it the
// rule's, which passes the agent's check and says it is a rule's.
func TestIntegrationAnAgentGetsARulesAnswer(t *testing.T) {
	store, keys := memory.New(), testKeys(t)
	clock := &fakeClock{now: time.Date(2026, 12, 26, 9, 0, 0, 0, time.UTC)}
	signer, err := blockeranswer.NewSigner(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	owner := role.LocalOwner("uid=1000").WithSignIn(role.SignIn{
		Method: role.SignInLocalSocket, Issuer: "local", Subject: "1000", At: clock.Now()})
	rs := rules.NewService(store, keys, rules.Options{Clock: clock.Now})
	file, err := rules.ParseFile([]byte(`{"rules": [{"kind": "retry-flaky-test", "repo": "acme/shop",
		"options": ["retry", "stop"], "answer": "retry"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rs.Propose(t.Context(), owner, mcptransport.LocalCustomer, file); err != nil {
		t.Fatal(err)
	}
	have, err := rs.List(t.Context(), mcptransport.LocalCustomer)
	if err != nil {
		t.Fatal(err)
	}
	if err := rs.Confirm(t.Context(), owner, mcptransport.LocalCustomer, have[0].ID, 1); err != nil {
		t.Fatal(err)
	}

	sock := filepath.Join(t.TempDir(), "run", "mcp.sock")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	ready, result := make(chan Addrs, 1), make(chan error, 1)
	go func() {
		result <- Run(ctx, Config{
			GRPCAddr: "127.0.0.1:0", HTTPAddr: "127.0.0.1:0", MCPSocketPath: sock,
			Authenticator: refuseAll{}, Version: "test", Logger: slog.New(slog.DiscardHandler),
			Sessions: AgentSessions{Store: store, Clock: clock.Now, Keys: keys, Signer: signer},
			Ready:    func(a Addrs) { ready <- a },
		})
	}()
	select {
	case <-ready:
	case err := <-result:
		t.Fatalf("Run returned before ready: %v", err)
	}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test-agent", Version: "test"}, nil).
		Connect(t.Context(), &mcp.StreamableClientTransport{
			Endpoint: "http://localhost/mcp", HTTPClient: unixClient(sock),
		}, nil)
	if err != nil {
		t.Fatal(err)
	}
	call := func(tool string, args map[string]any, out any) {
		t.Helper()
		res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: tool, Arguments: args})
		if err != nil || res.IsError {
			t.Fatalf("%s = (%+v, %v)", tool, res, err)
		}
		b, err := json.Marshal(res.StructuredContent)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(b, out); err != nil {
			t.Fatal(err)
		}
	}
	var raised struct {
		BlockerID string `json:"blocker_id"`
	}
	call("raise_blocker", map[string]any{"session_id": registerOver(t, cs), "question": "Run test X again?",
		"options": []string{"retry", "stop"}, "holds_up": "the merge", "level": "A",
		"kind": "retry-flaky-test", "repo": "acme/shop"}, &raised)
	var got struct {
		State   string         `json:"state"`
		Answer  verify.Answer  `json:"answer"`
		Blocker verify.Blocker `json:"blocker"`
	}
	call("wait_for_answer", map[string]any{"blocker_id": raised.BlockerID, "output_version": "v2"}, &got)
	pub := signer.PublicKey()
	trusted, err := verify.NewKeys(verify.Key{ID: pub.ID, PublicKey: pub.Key})
	if err != nil {
		t.Fatal(err)
	}
	v, err := verify.Check(raised.BlockerID, got.Blocker, got.Answer, clock.Now(), trusted)
	if err != nil || got.State != "answered" || v.Option != "retry" || v.Answerer.Kind != "rule" ||
		v.Answerer.Subject != have[0].ID+"/1" {
		t.Errorf("the agent got %s %+v, %v", got.State, v, err)
	}
	_ = cs.Close()
	cancel()
	if err := <-result; err != nil {
		t.Errorf("Run: %v", err)
	}
}
