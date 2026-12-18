package mcptransport

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/marcelomatao/dispatchyard/internal/config"
	"github.com/marcelomatao/dispatchyard/internal/identity/agent"
)

const testResource = "https://dy.example.test/mcp"

func newHTTPSHandler(t *testing.T, resource string) http.Handler {
	t.Helper()
	s, err := NewServer(ServerOptions{Version: "test"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { CloseSessions(s) })
	g, err := agent.New(agent.Config{
		Resource:             resource,
		AuthorizationServers: []string{"https://as.example.test"},
		Agents: []config.Agent{{Name: "build-bot", Issuer: "https://as.example.test",
			ClientID: "build-bot", Owner: "ops", Customer: "acme"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	h, err := NewHTTPSHandler(s, g, HTTPSOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func serve(t *testing.T, h http.Handler, method, host, path string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), method, "https://"+host+path, strings.NewReader(initialize))
	req.Host = host
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// Without a token an agent gets 401 and a challenge that points at the
// metadata, which is served at its well-known path.
func TestHTTPSHandlerChallengesWithoutAToken(t *testing.T) {
	h := newHTTPSHandler(t, testResource)
	rec := serve(t, h, http.MethodPost, "dy.example.test", "/mcp")
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status %d, want 401", rec.Code)
	}
	const meta = "https://dy.example.test/.well-known/oauth-protected-resource/mcp"
	if got := rec.Header().Get("WWW-Authenticate"); !strings.Contains(got, `resource_metadata="`+meta+`"`) {
		t.Errorf("WWW-Authenticate %q does not point at %s", got, meta)
	}
	rec = serve(t, h, http.MethodGet, "dy.example.test", "/.well-known/oauth-protected-resource/mcp")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"resource":"`+testResource+`"`) {
		t.Errorf("metadata: status %d, body %s", rec.Code, rec.Body)
	}
}

// The resource's own host is served, with or without its default port.
func TestHTTPSHandlerAdmitsTheResourceHost(t *testing.T) {
	for resource, hosts := range map[string][]string{
		testResource:                     {"dy.example.test", "DY.example.test", "dy.example.test:443"},
		"https://dy.example.test:8443/a": {"dy.example.test:8443"},
		"https://127.0.0.1:8443/mcp":     {"127.0.0.1:8443"},
	} {
		h := newHTTPSHandler(t, resource)
		path := resource[strings.Index(resource[len("https://"):], "/")+len("https://"):]
		for _, host := range hosts {
			if rec := serve(t, h, http.MethodPost, host, path); rec.Code != http.StatusUnauthorized {
				t.Errorf("%s, Host %s: status %d, want 401 from the guard", resource, host, rec.Code)
			}
		}
	}
}

// A request whose Host is not the resource's, as after DNS rebinding, is
// refused before the token is looked at, on the endpoint and the metadata.
func TestHTTPSHandlerRefusesAForeignHost(t *testing.T) {
	h := newHTTPSHandler(t, testResource)
	for _, c := range []struct{ host, path string }{
		{"evil.example", "/mcp"},
		{"dy.example.test.evil.example", "/mcp"},
		{"dy.example.test:8443", "/mcp"},
		{"localhost", "/mcp"},
		{"", "/mcp"},
		{"evil.example", "/.well-known/oauth-protected-resource/mcp"},
	} {
		rec := serve(t, h, http.MethodPost, c.host, c.path)
		if rec.Code != http.StatusForbidden {
			t.Errorf("Host %q, %s: status %d, want 403", c.host, c.path, rec.Code)
		}
	}
}

// Only the resource path and its metadata are the MCP handler's.
func TestHTTPSHandlerServesOnlyItsPaths(t *testing.T) {
	h := newHTTPSHandler(t, testResource)
	if rec := serve(t, h, http.MethodPost, "dy.example.test", "/mcp/other"); rec.Code != http.StatusNotFound {
		t.Errorf("status %d, want 404", rec.Code)
	}
}

func TestNewHTTPSHandlerRefusesAResourcePathItCannotRoute(t *testing.T) {
	s, err := NewServer(ServerOptions{Version: "test"})
	if err != nil {
		t.Fatal(err)
	}
	for _, resource := range []string{"https://dy.example.test", "https://dy.example.test/a%20b"} {
		g, err := agent.New(agent.Config{
			Resource: resource, AuthorizationServers: []string{"https://as.example.test"},
			Agents: []config.Agent{{Name: "a", Issuer: "https://as.example.test", ClientID: "a", Owner: "o", Customer: "c"}},
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := NewHTTPSHandler(s, g, HTTPSOptions{}); err == nil {
			t.Errorf("NewHTTPSHandler served MCP at %s", resource)
		}
	}
}

func TestHTTPSHandlerPaths(t *testing.T) {
	h := newHTTPSHandler(t, testResource)
	got := h.(*HTTPSHandler).Paths()
	want := []string{"/mcp", "/.well-known/oauth-protected-resource/mcp"}
	if !slices.Equal(got, want) {
		t.Errorf("Paths() = %q, want %q", got, want)
	}
}
