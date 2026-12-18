//go:build integration

package mcptransport

import (
	"crypto/sha256"
	"encoding/json"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/marcelomatao/dispatchyard/internal/blocker"
	"github.com/marcelomatao/dispatchyard/internal/blocker/answer"
	"github.com/marcelomatao/dispatchyard/internal/blocker/delegation"
	"github.com/marcelomatao/dispatchyard/internal/config"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/identity/agent"
	"github.com/marcelomatao/dispatchyard/internal/identity/role"
	"github.com/marcelomatao/dispatchyard/internal/store/sqlite"
)

// managedBroker is the broker's MCP endpoint over HTTPS on a SQLite log,
// with a signing key, and three registered agents of acme: build-bot and
// test-bot, which raise blockers, and release-manager, to which an admin
// delegated build-bot's level C blockers.
type managedBroker struct {
	*clusterBroker
	store   eventlog.Store
	trusted *answer.Keys
}

func startManagedBroker(t *testing.T) *managedBroker {
	t.Helper()
	store, err := sqlite.Open(t.Context(), filepath.Join(t.TempDir(), "events.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	seed := sha256.Sum256([]byte("test answer key"))
	signer, err := answer.NewSigner(seed[:])
	if err != nil {
		t.Fatal(err)
	}
	trusted, err := answer.NewKeys(signer.PublicKey())
	if err != nil {
		t.Fatal(err)
	}
	s, err := NewServer(ServerOptions{Version: "test", Log: store, Keys: testKeys(t), Signer: signer,
		AnswerWait: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	b := &clusterBroker{as: newSubscribeAS(t), srv: httptest.NewUnstartedServer(nil)}
	b.resource = "https://" + b.srv.Listener.Addr().String() + "/mcp"
	names := []string{"build-bot", "test-bot", "release-manager"}
	var agents []config.Agent
	for _, n := range names {
		agents = append(agents, config.Agent{Name: n, Issuer: b.as.srv.URL, ClientID: n, Owner: "ops", Customer: "acme"})
	}
	g, err := agent.New(agent.Config{Resource: b.resource, AuthorizationServers: []string{b.as.srv.URL},
		Agents: agents, HTTPClient: b.as.srv.Client()})
	if err != nil {
		t.Fatal(err)
	}
	h, err := NewHTTPSHandler(s, g, HTTPSOptions{})
	if err != nil {
		t.Fatal(err)
	}
	b.srv.Config.Handler = h
	b.srv.StartTLS()
	t.Cleanup(func() {
		CloseSessions(s)
		b.srv.Close()
	})

	// An admin delegates, as the admin API does, on the same log.
	ds := delegation.NewService(store, delegation.Options{Registered: func(c eventlog.CustomerID, n string) bool {
		return c == "acme" && slices.Contains(names, n)
	}})
	if _, err := ds.Delegate(t.Context(), role.NewIdentity("root@example.com", 0, role.Admin), delegation.Request{
		Customer: "acme", Agent: "release-manager", MaxLevel: blocker.LevelC,
		Scope: delegation.Scope{Agents: []string{"build-bot"}}, ExpiresAt: time.Now().Add(time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	return &managedBroker{clusterBroker: b, store: store, trusted: trusted}
}

// raise registers the agent and raises a level C blocker with options yes
// and no, and returns its id.
func (a *agentClient) raise(t *testing.T, question string) string {
	t.Helper()
	session := a.register(t)
	var out raiseBlockerOut
	call(t, a.cs, "raise_blocker", map[string]any{
		"session_id": session, "question": question, "options": []string{"yes", "no"},
		"holds_up": "the staging deploy", "level": "C",
		"evidence": []map[string]any{{"seen_at": timestamp(time.Now()), "text": "all tests pass"}},
	}, &out)
	return out.BlockerID
}

// The manager agent's answer, given over HTTPS with its own token, reaches
// the agent that raised the blocker through wait_for_answer, signed by the
// broker as the manager agent's, and Verify accepts it against the blocker
// the agent was sent before the answer existed. The same manager is
// refused a blocker outside its delegation's scope.
func TestIntegrationManagerAgentAnswersOverHTTPS(t *testing.T) {
	b := startManagedBroker(t)
	builder, manager, tester := b.connect(t, "build-bot"), b.connect(t, "release-manager"), b.connect(t, "test-bot")

	id := builder.raise(t, "Deploy to staging?")
	var first waitForAnswerOut
	call(t, builder.cs, "wait_for_answer", map[string]any{
		"blocker_id": id, "timeout_seconds": 1, "output_version": "v2"}, &first)
	if first.State != "pending" || first.Blocker == nil {
		t.Fatalf("before the answer, wait_for_answer = %+v", first)
	}
	blk, err := answer.ParseBlockerWire(id, *first.Blocker)
	if err != nil {
		t.Fatal(err)
	}

	var out answerOut
	call(t, manager.cs, "answer", map[string]any{
		"blocker_id": id, "option": "yes", "reason": "the release plan allows staging deploys"}, &out)
	if out != (answerOut{BlockerID: id, Accepted: true}) {
		t.Fatalf("answer = %+v", out)
	}

	var got waitForAnswerOut
	call(t, builder.cs, "wait_for_answer", map[string]any{"blocker_id": id, "output_version": "v2"}, &got)
	if got.State != "answered" || got.Answer == nil {
		t.Fatalf("wait_for_answer = %+v", got)
	}
	a, err := answer.ParseWire(*got.Answer)
	if err != nil {
		t.Fatal(err)
	}
	if err := answer.Verify(a, blk, time.Now(), b.trusted); err != nil {
		t.Errorf("Verify: %v", err)
	}
	if a.By.Kind != answer.ManagerAgent || a.By.Name != "release-manager" || a.By.Issuer != b.as.srv.URL ||
		a.By.Subject != "release-manager" || a.By.MaxLevel != blocker.LevelC ||
		a.SignIn.Method != answer.AgentToken || a.Option != "yes" || got.Answer.AnsweredBy != "release-manager" {
		t.Errorf("the answer %+v by %+v, signed in %+v", got.Answer, a.By, a.SignIn)
	}

	// test-bot's blocker is outside the delegation's scope.
	other := tester.raise(t, "Deploy the docs?")
	head, err := b.store.Head(t.Context(), "acme")
	if err != nil {
		t.Fatal(err)
	}
	res, err := manager.cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "answer", Arguments: map[string]any{
		"blocker_id": other, "option": "yes", "reason": "looks fine"}})
	if err != nil {
		t.Fatal(err)
	}
	if !res.IsError || !strings.Contains(text(res), "no delegation in force") {
		b, _ := json.Marshal(res)
		t.Errorf("outside the scope: %s", b)
	}
	after, err := b.store.Head(t.Context(), "acme")
	if err != nil {
		t.Fatal(err)
	}
	if after.Seq != head.Seq {
		t.Errorf("the refused answer grew the log from %d to %d", head.Seq, after.Seq)
	}
	var pending waitForAnswerOut
	call(t, tester.cs, "wait_for_answer", map[string]any{"blocker_id": other, "timeout_seconds": 1}, &pending)
	if pending.State != "pending" {
		t.Errorf("test-bot's blocker after the refusal: %+v", pending)
	}
}
