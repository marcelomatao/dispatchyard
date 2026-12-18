//go:build integration

package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/metadata"

	adminv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/admin/v1"
	"github.com/marcelomatao/dispatchyard/internal/agentsession"
	"github.com/marcelomatao/dispatchyard/internal/blocker"
	blockeranswer "github.com/marcelomatao/dispatchyard/internal/blocker/answer"
	"github.com/marcelomatao/dispatchyard/internal/identity/role"
	"github.com/marcelomatao/dispatchyard/internal/store/memory"
)

// namedBy names each caller by its authorization, a key of the map: the
// JSON gateway passes the Authorization header on as that metadata. It is
// for tests only.
type namedBy map[string]role.Identity

func (n namedBy) Authenticate(ctx context.Context, _ string) (context.Context, error) {
	md, _ := metadata.FromIncomingContext(ctx)
	if v := md.Get("authorization"); len(v) == 1 {
		if id, ok := n[v[0]]; ok {
			return role.NewContext(ctx, id), nil
		}
	}
	return nil, errors.New("not signed in")
}

// callJSON calls the JSON route as the caller named as, checks it answers
// 200 and returns the body.
func callJSON(t *testing.T, r *running, as, method, path, body string) map[string]any {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, "http://"+r.addrs.HTTP+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", as)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("%s %s = %d: %s", method, path, resp.StatusCode, raw)
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	return out
}

// items returns the list under key of a JSON body.
func items(body map[string]any, key string) []map[string]any {
	var out []map[string]any
	list, _ := body[key].([]any)
	for _, v := range list {
		if m, ok := v.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}

// TestIntegrationAdminCallsOverGRPCAndJSON makes every call of the admin
// API that local mode can serve, each over gRPC and over the JSON gateway,
// on a server with an event log: an agent's session and blockers, a
// signed-in operator's answers, and an admin's customers.
func TestIntegrationAdminCallsOverGRPCAndJSON(t *testing.T) {
	store, keys := memory.New(), testKeys(t)
	signer, err := blockeranswer.NewSigner(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	s, err := agentsession.New(store, agentsession.Options{}).Register(t.Context(),
		agentsession.Agent{Customer: "local", Name: "build-bot", Owner: "ana"}, "release")
	if err != nil {
		t.Fatal(err)
	}
	var raised []string
	for _, q := range []string{"Ship it?", "Tag it?"} {
		b, err := blocker.NewService(store, keys, blocker.Options{}).Raise(t.Context(),
			blocker.Caller{Agent: "build-bot", Customer: "local"},
			blocker.Input{SessionID: s.ID, Question: q, Options: []string{"yes", "no"}, HoldsUp: "the release", Level: "D"})
		if err != nil {
			t.Fatal(err)
		}
		raised = append(raised, b.ID)
	}
	operator := role.NewIdentity("ana@example.test", role.LevelD, role.Operator).WithSignIn(role.SignIn{
		Method: role.SignInOIDC, Issuer: "https://id.example.test", Subject: "ana", At: time.Now(),
	})
	r := startServerWith(t, namedBy{"operator": operator, "admin": role.NewIdentity("root@example.test", 0, role.Admin)},
		AgentSessions{Store: store, Keys: keys, Signer: signer})
	asOperator := metadata.AppendToOutgoingContext(t.Context(), "authorization", "operator")
	asAdmin := metadata.AppendToOutgoingContext(t.Context(), "authorization", "admin")

	// Over gRPC: read everything, answer the first blocker.
	agents, err := r.admin.ListAgents(asOperator, &adminv1.ListAgentsRequest{CustomerId: "local"})
	if err != nil || len(agents.GetAgents()) != 1 || agents.GetAgents()[0].GetLiveSessions() != 1 {
		t.Errorf("ListAgents = %v, %v", agents, err)
	}
	sessions, err := r.admin.ListSessions(asOperator, &adminv1.ListSessionsRequest{CustomerId: "local"})
	if err != nil || len(sessions.GetSessions()) != 1 || sessions.GetSessions()[0].GetLabel() != "release" {
		t.Errorf("ListSessions = %v, %v", sessions, err)
	}
	blockers, err := r.admin.ListBlockers(asOperator, &adminv1.ListBlockersRequest{CustomerId: "local"})
	if err != nil || len(blockers.GetBlockers()) != 2 {
		t.Errorf("ListBlockers = %v, %v", blockers, err)
	}
	got, err := r.admin.GetBlocker(asOperator, &adminv1.GetBlockerRequest{CustomerId: "local", BlockerId: raised[0]})
	if err != nil || got.GetQuestion() != "Ship it?" {
		t.Errorf("GetBlocker = %v, %v", got, err)
	}
	a, err := r.admin.AnswerBlocker(asOperator, &adminv1.AnswerBlockerRequest{
		CustomerId: "local", BlockerId: raised[0], Option: "yes", Reason: "the tests pass",
	})
	if err != nil || a.GetSignature() == "" || a.GetAnsweredBy() != "ana@example.test" {
		t.Errorf("AnswerBlocker = %v, %v", a, err)
	}
	answers, err := r.admin.ListAnswers(asOperator, &adminv1.ListAnswersRequest{CustomerId: "local"})
	if err != nil || len(answers.GetAnswers()) != 1 {
		t.Errorf("ListAnswers = %v, %v", answers, err)
	}
	if _, err := r.admin.CreateCustomer(asAdmin, &adminv1.CreateCustomerRequest{CustomerId: "acme"}); err != nil {
		t.Errorf("CreateCustomer = %v", err)
	}
	if _, err := r.admin.ListDelegations(asAdmin, &adminv1.ListDelegationsRequest{CustomerId: "local"}); err != nil {
		t.Errorf("ListDelegations = %v", err)
	}

	// Over JSON: the same reads, and the second blocker answered.
	if got := items(callJSON(t, r, "operator", "GET", "/v1/customers/local/agents", ""), "agents"); len(got) != 1 ||
		got[0]["name"] != "build-bot" {
		t.Errorf("GET agents = %v", got)
	}
	if got := items(callJSON(t, r, "operator", "GET", "/v1/customers/local/sessions", ""), "sessions"); len(got) != 1 {
		t.Errorf("GET sessions = %v", got)
	}
	if got := items(callJSON(t, r, "operator", "GET", "/v1/customers/local/blockers?states=BLOCKER_STATE_OPEN", ""),
		"blockers"); len(got) != 1 || got[0]["id"] != raised[1] {
		t.Errorf("GET open blockers = %v, want %s", got, raised[1])
	}
	if got := callJSON(t, r, "operator", "GET", "/v1/customers/local/blockers/"+raised[1], ""); got["question"] != "Tag it?" {
		t.Errorf("GET the blocker = %v", got)
	}
	answer := callJSON(t, r, "operator", "POST", "/v1/customers/local/blockers/"+raised[1]+":answer",
		`{"option": "no", "reason": "not yet", "ttl": "3600s"}`)
	if answer["option"] != "no" || answer["signature"] == "" || answer["signInMethod"] != "oidc" {
		t.Errorf("POST answer = %v", answer)
	}
	if got := items(callJSON(t, r, "operator", "GET", "/v1/customers/local/answers", ""), "answers"); len(got) != 2 ||
		got[1]["blockerId"] != raised[1] {
		t.Errorf("GET answers = %v", got)
	}
	callJSON(t, r, "admin", "POST", "/v1/customers", `{"customer_id": "globex"}`)
	if got := items(callJSON(t, r, "admin", "GET", "/v1/customers", ""), "customers"); len(got) != 3 {
		t.Errorf("GET customers = %v, want local, acme and globex", got)
	}
	if got := callJSON(t, r, "admin", "GET", "/v1/customers/local/delegations", ""); len(items(got, "delegations")) != 0 {
		t.Errorf("GET delegations = %v", got)
	}
}
