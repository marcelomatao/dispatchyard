//go:build integration

package server

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/coreos/go-oidc/v3/oidc/oidctest"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	adminv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/admin/v1"
	"github.com/marcelomatao/dispatchyard/internal/agentsession"
	"github.com/marcelomatao/dispatchyard/internal/blocker"
	blockeranswer "github.com/marcelomatao/dispatchyard/internal/blocker/answer"
	"github.com/marcelomatao/dispatchyard/internal/store/memory"
)

// idToken returns an ID token from the cluster's provider for ana, in
// groups, changed by change, which may set or delete claims.
func (c *runningCluster) idToken(t *testing.T, groups []string, change func(map[string]any)) string {
	t.Helper()
	now := time.Now()
	claims := map[string]any{
		"iss": c.issuer, "sub": "ana", "aud": "dispatchyard", "iat": now.Unix(), "exp": now.Add(time.Hour).Unix(),
		"auth_time": now.Unix(), "email": "ana@example.test", "email_verified": true, "groups": groups,
	}
	if change != nil {
		change(claims)
	}
	raw, err := json.Marshal(claims)
	if err != nil {
		t.Fatal(err)
	}
	return oidctest.SignIDToken(c.idpKey, "k1", "RS256", string(raw))
}

// call calls the JSON route as the bearer of token, none when empty, and
// returns the status code.
func (c *runningCluster) call(t *testing.T, method, path, token, body string) int {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, c.base+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := c.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	return resp.StatusCode
}

// grpcAdmin returns a gRPC client of the cluster's admin API, over TLS on
// the same listener.
func (c *runningCluster) grpcAdmin(t *testing.T) adminv1.AdminServiceClient {
	t.Helper()
	conn, err := grpc.NewClient(strings.TrimPrefix(c.base, "https://"),
		grpc.WithTransportCredentials(credentials.NewClientTLSFromCert(c.roots, "")))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return adminv1.NewAdminServiceClient(conn)
}

// withBearer is the test's context, sending token as the caller's bearer.
func withBearer(t *testing.T, token string) context.Context {
	t.Helper()
	return metadata.AppendToOutgoingContext(t.Context(), "authorization", "Bearer "+token)
}

// TestIntegrationClusterServesTheAdminAPI calls the admin API in cluster
// mode, over JSON and gRPC on the HTTPS listener, as people named by
// their ID tokens.
func TestIntegrationClusterServesTheAdminAPI(t *testing.T) {
	c := startClusterWith(t, AgentSessions{Store: memory.New(), Keys: testKeys(t)})
	viewer := c.idToken(t, []string{"dy-viewers"}, nil)
	admin := c.idToken(t, []string{"dy-admins"}, nil)

	for _, tc := range []struct {
		method, path, token, body string
		want                      int
	}{
		{"GET", "/v1/health", "", "", http.StatusOK},
		{"GET", "/v1/version", viewer, "", http.StatusOK},
		{"GET", "/v1/customers/acme/agents", viewer, "", http.StatusOK},
		{"GET", "/v1/customers/acme/blockers", viewer, "", http.StatusOK},
		{"GET", "/v1/customers/globex/blockers", viewer, "", http.StatusNotFound},
		{"GET", "/v1/customers", viewer, "", http.StatusForbidden},
		{"GET", "/v1/customers", admin, "", http.StatusOK},
		{"POST", "/v1/customers", admin, `{"customer_id": "globex"}`, http.StatusOK},
		{"GET", "/v1/customers/globex/blockers", viewer, "", http.StatusOK},
	} {
		if got := c.call(t, tc.method, tc.path, tc.token, tc.body); got != tc.want {
			t.Errorf("%s %s = %d, want %d", tc.method, tc.path, got, tc.want)
		}
	}

	client := c.grpcAdmin(t)
	got, err := client.ListCustomers(withBearer(t, admin), &adminv1.ListCustomersRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if n := len(got.GetCustomers()); n != 2 || got.GetCustomers()[0].GetId() != "acme" {
		t.Errorf("ListCustomers = %v, want acme then globex", got.GetCustomers())
	}
	if _, err = client.ListCustomers(withBearer(t, viewer), &adminv1.ListCustomersRequest{}); err != nil {
		t.Errorf("ListCustomers as a viewer = %v; a viewer may read every customer", err)
	}
}

// A person whose roles count for one customer reaches that one alone through
// the served API, and creates none.
func TestIntegrationClusterKeepsAPersonToTheirCustomer(t *testing.T) {
	c := startClusterWith(t, AgentSessions{Store: memory.New(), Keys: testKeys(t)})
	admin, theirs := c.idToken(t, []string{"dy-admins"}, nil), c.idToken(t, []string{"globex-people"}, nil)
	if got := c.call(t, "POST", "/v1/customers", admin, `{"customer_id": "globex"}`); got != http.StatusOK {
		t.Fatalf("create globex = %d", got)
	}
	for _, tc := range []struct {
		method, path, body string
		want               int
	}{
		{"GET", "/v1/customers", "", http.StatusOK},
		{"GET", "/v1/version", "", http.StatusOK},
		{"GET", "/v1/customers/globex/blockers", "", http.StatusOK},
		{"GET", "/v1/customers/acme/blockers", "", http.StatusForbidden},
		{"GET", "/v1/customers/acme/blockers?customer_id=globex", "", http.StatusForbidden},
		{"GET", "/v1/customers/nobody/blockers", "", http.StatusForbidden},
		{"POST", "/v1/customers", `{"customer_id": "globex-2"}`, http.StatusForbidden},
	} {
		if got := c.call(t, tc.method, tc.path, theirs, tc.body); got != tc.want {
			t.Errorf("%s %s = %d, want %d", tc.method, tc.path, got, tc.want)
		}
	}
	all, err := c.grpcAdmin(t).ListCustomers(withBearer(t, theirs), &adminv1.ListCustomersRequest{})
	if err != nil || len(all.GetCustomers()) != 1 || all.GetCustomers()[0].GetId() != "globex" {
		t.Errorf("the customers they see = %v, %v, want globex alone", all.GetCustomers(), err)
	}
}

// TestIntegrationClusterAdminAPIRefusesBadTokens refuses, over JSON and
// gRPC, a call with no token or with one the provider did not issue for
// the broker or that is no longer good.
func TestIntegrationClusterAdminAPIRefusesBadTokens(t *testing.T) {
	c := startClusterWith(t, AgentSessions{Store: memory.New(), Keys: testKeys(t)})
	stranger, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	groups := []string{"dy-viewers"}
	client := c.grpcAdmin(t)
	for _, tc := range []struct {
		name, token string
	}{
		{"no token", ""},
		{"an expired token", c.idToken(t, groups, func(m map[string]any) {
			m["iat"], m["exp"] = time.Now().Add(-2*time.Hour).Unix(), time.Now().Add(-time.Hour).Unix()
		})},
		{"a token for another client", c.idToken(t, groups, func(m map[string]any) { m["aud"] = "someone-else" })},
		{"a token from another issuer", c.idToken(t, groups, func(m map[string]any) { m["iss"] = "https://idp.example.test" })},
		{"a token signed by another key", func() string {
			raw, _ := json.Marshal(map[string]any{"iss": c.issuer, "sub": "ana", "aud": "dispatchyard",
				"exp": time.Now().Add(time.Hour).Unix(), "groups": groups})
			return oidctest.SignIDToken(stranger, "k1", "RS256", string(raw))
		}()},
		{"not a token", "not-a-token"},
	} {
		if got := c.call(t, "GET", "/v1/version", tc.token, ""); got != http.StatusUnauthorized {
			t.Errorf("%s: GET /v1/version = %d, want 401", tc.name, got)
		}
		ctx := t.Context()
		if tc.token != "" {
			ctx = withBearer(t, tc.token)
		}
		if _, err := client.Version(ctx, &adminv1.VersionRequest{}); status.Code(err) != codes.Unauthenticated {
			t.Errorf("%s: gRPC Version = %v, want Unauthenticated", tc.name, err)
		}
	}
}

// TestIntegrationClusterAnswerNeedsARecentSignIn answers a level D
// blocker in cluster mode as operators: one whose token gives no sign-in
// time, or one too old, must sign in again; a viewer may not answer. The
// cluster here has no key to sign answers with, so even a fresh sign-in
// gets 503; TestIntegrationClusterAnswersWithItsSigningKey covers one that
// has.
func TestIntegrationClusterAnswerNeedsARecentSignIn(t *testing.T) {
	store, keys := memory.New(), testKeys(t)
	sessions := agentsession.New(store, agentsession.Options{})
	s, err := sessions.Register(t.Context(), agentsession.Agent{Customer: "acme", Name: "build-bot", Owner: "ops"}, "")
	if err != nil {
		t.Fatal(err)
	}
	raised, err := blocker.NewService(store, keys, blocker.Options{}).Raise(t.Context(),
		blocker.Caller{Agent: "build-bot", Customer: "acme"},
		blocker.Input{SessionID: s.ID, Question: "Ship it?", HoldsUp: "the release", Level: "D"})
	if err != nil {
		t.Fatal(err)
	}
	c := startClusterWith(t, AgentSessions{Store: store, Keys: keys})
	ops := []string{"dy-operators"}
	path := "/v1/customers/acme/blockers/" + raised.ID + ":answer"
	for _, tc := range []struct {
		name  string
		token string
		want  int
	}{
		{"a viewer", c.idToken(t, []string{"dy-viewers"}, nil), http.StatusForbidden},
		{"no sign-in time", c.idToken(t, ops, func(m map[string]any) { delete(m, "auth_time") }), http.StatusUnauthorized},
		{"a sign-in 20 minutes old", c.idToken(t, ops, func(m map[string]any) {
			m["auth_time"] = time.Now().Add(-20 * time.Minute).Unix()
		}), http.StatusUnauthorized},
		{"a fresh sign-in", c.idToken(t, ops, nil), http.StatusServiceUnavailable},
	} {
		if got := c.call(t, "POST", path, tc.token, `{"text": "yes"}`); got != tc.want {
			t.Errorf("%s: POST %s = %d, want %d", tc.name, path, got, tc.want)
		}
	}
	if got := c.call(t, "GET", "/v1/customers/acme/blockers/"+raised.ID, c.idToken(t, ops, nil), ""); got != http.StatusOK {
		t.Errorf("GET the blocker = %d, want 200", got)
	}
}

// TestIntegrationClusterAnswersWithItsSigningKey answers a level D blocker
// in cluster mode as an operator with a fresh sign-in, on a broker that has
// its answer signing key, and reads the answer back.
func TestIntegrationClusterAnswersWithItsSigningKey(t *testing.T) {
	store, keys := memory.New(), testKeys(t)
	sessions := agentsession.New(store, agentsession.Options{})
	s, err := sessions.Register(t.Context(), agentsession.Agent{Customer: "acme", Name: "build-bot", Owner: "ops"}, "")
	if err != nil {
		t.Fatal(err)
	}
	raised, err := blocker.NewService(store, keys, blocker.Options{}).Raise(t.Context(),
		blocker.Caller{Agent: "build-bot", Customer: "acme"},
		blocker.Input{SessionID: s.ID, Question: "Ship it?", HoldsUp: "the release", Level: "D"})
	if err != nil {
		t.Fatal(err)
	}
	signer, err := blockeranswer.NewSigner(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	c := startClusterWith(t, AgentSessions{Store: store, Keys: keys, Signer: signer})
	ops := c.idToken(t, []string{"dy-operators"}, nil)
	path := "/v1/customers/acme/blockers/" + raised.ID + ":answer"
	if got := c.call(t, "POST", path, ops, `{"text": "yes"}`); got != http.StatusOK {
		t.Fatalf("POST %s = %d, want 200", path, got)
	}
	if got := c.call(t, "POST", path, ops, `{"text": "again"}`); got == http.StatusOK {
		t.Errorf("a second answer to the same blocker = %d, want a refusal", got)
	}
	if got := c.call(t, "GET", "/v1/customers/acme/answers", ops, ""); got != http.StatusOK {
		t.Errorf("GET the answers = %d, want 200", got)
	}
}

// TestIntegrationClusterDelegations lets an admin delegate to a manager
// agent over JSON, then list and revoke the delegation over gRPC.
func TestIntegrationClusterDelegations(t *testing.T) {
	c := startClusterWith(t, AgentSessions{Store: memory.New(), Keys: testKeys(t)})
	admin := c.idToken(t, []string{"dy-admins"}, nil)
	expiry := time.Now().Add(24 * time.Hour).UTC().Format(time.RFC3339)
	body := `{"agent": "lead-bot", "max_level": "LEVEL_C", "agents": ["build-bot"], "expire_time": "` + expiry + `"}`
	if got := c.call(t, "POST", "/v1/customers/acme/delegations", admin, body); got != http.StatusOK {
		t.Fatalf("POST delegations = %d, want 200", got)
	}
	client := c.grpcAdmin(t)
	list, err := client.ListDelegations(withBearer(t, admin), &adminv1.ListDelegationsRequest{CustomerId: "acme"})
	if err != nil {
		t.Fatal(err)
	}
	ds := list.GetDelegations()
	if len(ds) != 1 || ds[0].GetAgent() != "lead-bot" || ds[0].GetGrantedBy() != "ana@example.test" || !ds[0].GetInForce() {
		t.Fatalf("ListDelegations = %v", ds)
	}
	revoked, err := client.RevokeDelegation(withBearer(t, admin),
		&adminv1.RevokeDelegationRequest{CustomerId: "acme", DelegationId: ds[0].GetId()})
	if err != nil || revoked.GetInForce() {
		t.Errorf("RevokeDelegation = %v, %v", revoked, err)
	}
	operator := c.idToken(t, []string{"dy-operators"}, nil)
	if got := c.call(t, "POST", "/v1/customers/acme/delegations", operator, body); got != http.StatusForbidden {
		t.Errorf("POST delegations as an operator = %d, want 403", got)
	}
}
