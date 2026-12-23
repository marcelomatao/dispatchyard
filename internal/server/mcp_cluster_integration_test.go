//go:build integration

package server

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	jose "github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/marcelomatao/dispatchyard/internal/config"
	"github.com/marcelomatao/dispatchyard/internal/identity/agent"
	"github.com/marcelomatao/dispatchyard/internal/transport/mcp/mcptest"
)

// testAS is an OAuth authorization server for agents, on a loopback TLS
// listener: its metadata and its signing keys, and tokens it signs in the
// test.
type testAS struct {
	srv *httptest.Server
	key jose.JSONWebKey
}

func newTestAS(t *testing.T) *testAS {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	as := &testAS{key: jose.JSONWebKey{Key: k, KeyID: "as-key-1", Algorithm: string(jose.ES256), Use: "sig"}}
	mux := http.NewServeMux()
	as.srv = httptest.NewTLSServer(mux)
	t.Cleanup(as.srv.Close)
	writeJSON := func(w http.ResponseWriter, v any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(v)
	}
	mux.HandleFunc("GET /.well-known/oauth-authorization-server", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, map[string]any{"issuer": as.srv.URL, "jwks_uri": as.srv.URL + "/jwks"})
	})
	mux.HandleFunc("GET /jwks", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, jose.JSONWebKeySet{Keys: []jose.JSONWebKey{as.key.Public()}})
	})
	return as
}

// agentConfig is the guard's configuration for the resource, with two
// registered agents of customer acme, build-bot and lead-bot.
func (as *testAS) agentConfig(resource string) agent.Config {
	return agent.Config{
		Resource:             resource,
		AuthorizationServers: []string{as.srv.URL},
		Agents: []config.Agent{
			{Name: "build-bot", Issuer: as.srv.URL, ClientID: "build-bot", Owner: "ops", Customer: "acme"},
			{Name: "lead-bot", Issuer: as.srv.URL, ClientID: "lead-bot", Owner: "ops", Customer: "acme"},
		},
		HTTPClient: as.srv.Client(),
	}
}

// token returns an access token for client, issued for resource.
func (as *testAS) token(t *testing.T, client, resource string) string {
	t.Helper()
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.ES256, Key: as.key},
		(&jose.SignerOptions{}).WithType("at+jwt"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	raw, err := jwt.Signed(signer).Claims(map[string]any{
		"iss": as.srv.URL, "sub": client, "client_id": client, "aud": resource,
		"scope": agent.ScopeAgent, "iat": now.Unix(), "exp": now.Add(5 * time.Minute).Unix(),
		"jti": rand.Text(),
	}).Serialize()
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// heldListener opens a loopback listener on a port of the kernel's
// choosing, for a broker whose settings must name its address before it
// starts: the broker serves on it, so the port is held from the moment it
// is picked, and no other test can take it in between.
func heldListener(t *testing.T) net.Listener {
	t.Helper()
	var lc net.ListenConfig
	l, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	return l
}

// bearer adds an Authorization header to every request.
type bearer struct {
	token string
	next  http.RoundTripper
}

func (b bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.token)
	return b.next.RoundTrip(r)
}

// A registered agent with a token for the broker's resource lists the six
// tools over HTTPS.
func TestIntegrationClusterServesMCPToAnAgent(t *testing.T) {
	c := startCluster(t)
	resource := c.base + "/mcp"
	client := &http.Client{Transport: bearer{c.as.token(t, "build-bot", resource), c.client.Transport}}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "build-bot", Version: "test"}, nil).
		Connect(t.Context(), &mcp.StreamableClientTransport{Endpoint: resource, HTTPClient: client}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()
	mcptest.CheckTools(t, cs)
}

// Without a token an agent gets 401 with a challenge that points at the
// protected resource metadata, which names the authorization server.
func TestIntegrationClusterChallengesAnAgentWithoutAToken(t *testing.T) {
	c := startCluster(t)
	resp := c.post(t, "/mcp", "")
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("POST /mcp = %d, want 401", resp.StatusCode)
	}
	meta := c.base + "/.well-known/oauth-protected-resource/mcp"
	if got := resp.Header.Get("WWW-Authenticate"); !strings.HasPrefix(got, "Bearer ") ||
		!strings.Contains(got, `resource_metadata="`+meta+`"`) {
		t.Fatalf("WWW-Authenticate = %q, want a Bearer challenge pointing at %s", got, meta)
	}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, meta, nil)
	if err != nil {
		t.Fatal(err)
	}
	got, err := c.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer got.Body.Close()
	var doc struct {
		Resource             string   `json:"resource"`
		AuthorizationServers []string `json:"authorization_servers"`
	}
	if err := json.NewDecoder(got.Body).Decode(&doc); err != nil {
		t.Fatal(err)
	}
	if doc.Resource != c.base+"/mcp" || len(doc.AuthorizationServers) != 1 || doc.AuthorizationServers[0] != c.as.srv.URL {
		t.Errorf("metadata = %+v, want the resource and its authorization server", doc)
	}
}

// A request whose Host is not the resource's is refused, even with a good
// token, and a token issued for another resource is refused.
func TestIntegrationClusterRefusesMCPRequests(t *testing.T) {
	c := startCluster(t)
	good := c.as.token(t, "build-bot", c.base+"/mcp")
	for name, tc := range map[string]struct {
		host, token string
		want        int
	}{
		"a foreign Host":                     {"evil.example", good, http.StatusForbidden},
		"a foreign Host on the same port":    {"evil.example:" + c.port(), good, http.StatusForbidden},
		"localhost for a 127.0.0.1 resource": {"localhost:" + c.port(), good, http.StatusForbidden},
		"a token for another resource":       {"", c.as.token(t, "build-bot", "https://other.example/mcp"), http.StatusUnauthorized},
		"a token of an unregistered client":  {"", c.as.token(t, "stranger", c.base+"/mcp"), http.StatusForbidden},
		"the resource's host and a token":    {"", good, http.StatusOK},
	} {
		t.Run(name, func(t *testing.T) {
			resp := c.postAs(t, "/mcp", tc.host, tc.token)
			if resp.StatusCode != tc.want {
				t.Errorf("status %d, want %d", resp.StatusCode, tc.want)
			}
		})
	}
}

// post sends an MCP initialize request to path with no token.
func (c *runningCluster) post(t *testing.T, path, token string) answer {
	t.Helper()
	return c.postAs(t, path, "", token)
}

// postAs sends an MCP initialize request to path with the Host host (the
// URL's when empty) and the bearer token, if any.
func (c *runningCluster) postAs(t *testing.T, path, host, token string) answer {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, c.base+path, strings.NewReader(initializeBody))
	if err != nil {
		t.Fatal(err)
	}
	if host != "" {
		req.Host = host
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := c.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	return answer{StatusCode: resp.StatusCode, Header: resp.Header, TLS: resp.TLS}
}

// port returns the port the cluster listens on.
func (c *runningCluster) port() string {
	_, port, _ := net.SplitHostPort(strings.TrimPrefix(c.base, "https://"))
	return port
}
