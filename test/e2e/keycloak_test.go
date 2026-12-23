//go:build e2e

package e2e

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// keycloakClients are the clients of the test realm that get agent tokens.
// All but stranger-bot are registered as agents at the broker.
var keycloakClients = []string{"build-bot", "no-scope-bot", "billing-bot", "short-lived-bot", "stranger-bot"}

// TestE2EAgentTokensFromKeycloak runs the agent's side of the MCP
// authorization flow against a real provider, Keycloak, and a cluster-mode
// broker that trusts it: an agent follows the broker's metadata to
// Keycloak, gets a token with client credentials and calls register and
// raise_blocker over MCP HTTPS. Tokens Keycloak issues without the scope,
// for another audience, to an unregistered client or that have expired are
// refused with the status the MCP authorization spec asks for.
func TestE2EAgentTokensFromKeycloak(t *testing.T) {
	dir := t.TempDir()
	ca := newTestCA(t, dir)
	held := holdAddr(t)
	kcAddr, brokerAddr := freeAddr(t), held.addr()
	resource := "https://" + brokerAddr + "/mcp"

	secrets := map[string]string{"dispatchyard": rand.Text()}
	for _, c := range keycloakClients {
		secrets[c] = rand.Text()
	}
	kc := startKeycloak(t, dir, ca, kcAddr, map[string]string{
		"Resource":            resource,
		"OtherResource":       "https://billing.example.test/api",
		"BrokerURL":           "https://" + brokerAddr,
		"PeopleSecret":        secrets["dispatchyard"],
		"BuildBotSecret":      secrets["build-bot"],
		"NoScopeBotSecret":    secrets["no-scope-bot"],
		"BillingBotSecret":    secrets["billing-bot"],
		"ShortLivedBotSecret": secrets["short-lived-bot"],
		"StrangerBotSecret":   secrets["stranger-bot"],
	}, secrets)

	// People sign in through the same realm, and every agent but
	// stranger-bot is registered at it.
	peopleSecret := filepath.Join(dir, "keycloak-client-secret")
	if err := os.WriteFile(peopleSecret, []byte(secrets["dispatchyard"]+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	agentsFile := filepath.Join(dir, "keycloak-agents.json")
	writeKeycloakAgents(t, agentsFile, kc.issuer, "build-bot", "no-scope-bot", "billing-bot", "short-lived-bot")
	base := startClusterBrokerWith(t, dir, ca, held, kc.issuer, brokerOptions{
		settings: map[string]string{"agents_file": agentsFile, "oidc_client_secret_file": peopleSecret},
	})
	if base+"/mcp" != resource {
		t.Fatalf("the broker serves %s, want %s", base, resource)
	}
	probe := newMCPProbe(t, ca, resource)

	// The short-lived token is taken first, so its wait overlaps the rest.
	// Within the broker's 30 seconds of clock skew it still gets in, so it
	// is refused at the end for its age alone.
	shortLived := kc.token(t, "short-lived-bot", "")
	_, _, shortExp := tokenParts(t, shortLived)
	if code, challenge := probe.call(t, shortLived); code == http.StatusUnauthorized || code == http.StatusForbidden {
		t.Fatalf("short-lived-bot's fresh token = %d, %q; want it let in", code, challenge)
	}

	// An agent learns from the broker which provider to ask.
	if got := probe.authorizationServers(t, base+"/.well-known/oauth-protected-resource/mcp"); !slices.Equal(got, []string{kc.issuer}) {
		t.Fatalf("the broker's metadata names %v, want the realm %s", got, kc.issuer)
	}

	t.Run("an agent gets a token and calls the broker", func(t *testing.T) {
		tok := kc.token(t, "build-bot", "dispatchyard:agent")
		header, claims, _ := tokenParts(t, tok)
		t.Logf("build-bot's token: header fields %v, claims %v", header, claims)
		// What docs/agent-tokens.md says Keycloak's token holds.
		if typ := tokenType(t, tok); typ != "at+jwt" {
			t.Errorf("build-bot's token has typ %q, want at+jwt, as the client asks", typ)
		}
		for _, want := range []string{"iss", "aud", "exp", "scope", "azp", "client_id"} {
			if !slices.Contains(claims, want) {
				t.Errorf("build-bot's token has no %s claim", want)
			}
		}
		call, stop := connectWithToken(t, ca, resource, tok)
		defer stop()
		var reg struct {
			SessionID string `json:"session_id"`
		}
		call("register", map[string]any{}, &reg)
		var out struct {
			BlockerID string `json:"blocker_id"`
		}
		call("raise_blocker", map[string]any{
			"session_id": reg.SessionID, "question": "Tag release 1.2 now?",
			"options": []string{"tag it", "wait"}, "holds_up": "the release", "level": "A",
			"deadline": time.Now().UTC().Add(time.Hour).Format(time.RFC3339),
		}, &out)
		if reg.SessionID == "" || out.BlockerID == "" {
			t.Fatalf("register gave session %q and raise_blocker blocker %q, want both", reg.SessionID, out.BlockerID)
		}
	})

	t.Run("a token without the scope gets 403 insufficient_scope", func(t *testing.T) {
		code, challenge := probe.call(t, kc.token(t, "no-scope-bot", ""))
		if code != http.StatusForbidden || !strings.Contains(challenge, `error="insufficient_scope"`) ||
			!strings.Contains(challenge, `scope="dispatchyard:agent"`) {
			t.Errorf("no-scope-bot's call = %d, %q; want 403 with insufficient_scope for dispatchyard:agent", code, challenge)
		}
	})

	t.Run("a token for another audience gets 401", func(t *testing.T) {
		code, challenge := probe.call(t, kc.token(t, "billing-bot", ""))
		if code != http.StatusUnauthorized || !strings.Contains(challenge, `error="invalid_token"`) {
			t.Errorf("billing-bot's call = %d, %q; want 401 invalid_token", code, challenge)
		}
	})

	t.Run("an unregistered client gets 403", func(t *testing.T) {
		code, challenge := probe.call(t, kc.token(t, "stranger-bot", ""))
		if code != http.StatusForbidden || strings.Contains(challenge, "insufficient_scope") {
			t.Errorf("stranger-bot's call = %d, %q; want 403 for a client that is not registered", code, challenge)
		}
	})

	t.Run("an expired token gets 401", func(t *testing.T) {
		wait := time.NewTimer(time.Until(shortExp.Add(30*time.Second + 2*time.Second)))
		defer wait.Stop()
		select {
		case <-wait.C:
		case <-t.Context().Done():
			t.Fatal(t.Context().Err())
		}
		code, challenge := probe.call(t, shortLived)
		if code != http.StatusUnauthorized || !strings.Contains(challenge, `error="invalid_token"`) {
			t.Errorf("short-lived-bot's expired token = %d, %q; want 401 invalid_token", code, challenge)
		}
	})
}

// writeKeycloakAgents writes an agents file registering each client of the
// realm at issuer as an agent of customer acme.
func writeKeycloakAgents(t *testing.T, path, issuer string, clients ...string) {
	t.Helper()
	type entry struct {
		Name     string `json:"name"`
		Issuer   string `json:"issuer"`
		ClientID string `json:"client_id"`
		Owner    string `json:"owner"`
		Customer string `json:"customer"`
	}
	var file struct {
		Agents []entry `json:"agents"`
	}
	for _, c := range clients {
		file.Agents = append(file.Agents, entry{Name: c, Issuer: issuer, ClientID: c, Owner: "ops", Customer: "acme"})
	}
	b, err := json.Marshal(file)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
}

// mcpProbe sends single requests to the broker's MCP endpoint, to read the
// status and challenge a token gets.
type mcpProbe struct {
	resource string
	client   *http.Client
}

func newMCPProbe(t *testing.T, ca *testCA, resource string) *mcpProbe {
	t.Helper()
	p := &mcpProbe{
		resource: resource,
		client:   &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: ca.pool, MinVersion: tls.VersionTLS12}}},
	}
	t.Cleanup(p.client.CloseIdleConnections)
	return p
}

// initialize is the first request an MCP client sends.
const initialize = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18",` +
	`"capabilities":{},"clientInfo":{"name":"probe","version":"test"}}}`

// call sends an initialize request with token and returns the status and
// the WWW-Authenticate header.
func (p *mcpProbe) call(t *testing.T, token string) (int, string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), stepTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.resource, strings.NewReader(initialize))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := p.client.Do(req)
	if err != nil {
		t.Fatalf("POST %s: %v", p.resource, err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	return resp.StatusCode, resp.Header.Get("WWW-Authenticate")
}

// authorizationServers returns the authorization servers the protected
// resource metadata at metadataURL names.
func (p *mcpProbe) authorizationServers(t *testing.T, metadataURL string) []string {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), stepTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, metadataURL, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := p.client.Do(req)
	if err != nil {
		t.Fatalf("GET %s: %v", metadataURL, err)
	}
	defer resp.Body.Close()
	var doc struct {
		Resource             string   `json:"resource"`
		AuthorizationServers []string `json:"authorization_servers"`
	}
	if resp.StatusCode != http.StatusOK || json.NewDecoder(resp.Body).Decode(&doc) != nil || doc.Resource != p.resource {
		t.Fatalf("GET %s = %d, want 200 with the metadata of %s", metadataURL, resp.StatusCode, p.resource)
	}
	return doc.AuthorizationServers
}

// connectWithToken connects an MCP client to resource with token in every
// request, and returns a func that calls its tools and one that ends the
// connection.
func connectWithToken(t *testing.T, ca *testCA, resource, token string) (mcpCall, func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	transport := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: ca.pool, MinVersion: tls.VersionTLS12}}
	client := &http.Client{Transport: bearerToken{token: token, next: transport}}
	connectCtx, connected := context.WithTimeout(ctx, stepTimeout)
	defer connected()
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "build-bot", Version: "test"}, nil).
		Connect(connectCtx, &mcp.StreamableClientTransport{Endpoint: resource, HTTPClient: client}, nil)
	if err != nil {
		cancel()
		t.Fatalf("connect to %s: %v", resource, err)
	}
	stop := func() {
		_ = cs.Close()
		cancel()
		transport.CloseIdleConnections()
	}
	call := func(name string, args map[string]any, out any) {
		t.Helper()
		ctx, cancel := context.WithTimeout(ctx, stepTimeout)
		defer cancel()
		res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
		if err != nil || res.IsError {
			t.Fatalf("%s = (%+v, %v)", name, res, err)
		}
		b, err := json.Marshal(res.StructuredContent)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(b, out); err != nil {
			t.Fatalf("%s's result %s: %v", name, b, err)
		}
	}
	return call, stop
}
