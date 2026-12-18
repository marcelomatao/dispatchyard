package mcptransport

import (
	"context"
	"crypto/sha256"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"testing"

	"github.com/marcelomatao/dispatchyard/internal/blocker/answer"
	"github.com/marcelomatao/dispatchyard/internal/config"
	"github.com/marcelomatao/dispatchyard/internal/identity/agent"
	"github.com/marcelomatao/dispatchyard/internal/identity/local"
)

// testAnswerKey is the public half of a test-only signing key.
func testAnswerKey(t *testing.T) answer.PublicKey {
	t.Helper()
	seed := sha256.Sum256([]byte("test answer key"))
	s, err := answer.NewSigner(seed[:])
	if err != nil {
		t.Fatal(err)
	}
	return s.PublicKey()
}

func newHTTPSHandlerWithKeys(t *testing.T, keys ...answer.PublicKey) *HTTPSHandler {
	t.Helper()
	s, err := NewServer(ServerOptions{Version: "test"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { CloseSessions(s) })
	g, err := agent.New(agent.Config{
		Resource: testResource, AuthorizationServers: []string{"https://as.example.test"},
		Agents: []config.Agent{{Name: "build-bot", Issuer: "https://as.example.test",
			ClientID: "build-bot", Owner: "ops", Customer: "acme"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	h, err := NewHTTPSHandler(s, g, HTTPSOptions{AnswerKeys: keys})
	if err != nil {
		t.Fatal(err)
	}
	return h
}

// get sends a GET for path with the given Host, over a connection whose
// peer is peer (none when nil).
func get(t *testing.T, h http.Handler, method, host, path string, peer *local.Peer) *httptest.ResponseRecorder {
	t.Helper()
	ctx := t.Context()
	if peer != nil {
		ctx = context.WithValue(ctx, peerKey{}, *peer)
	}
	req := httptest.NewRequestWithContext(ctx, method, "https://"+host+path, nil)
	req.Host = host
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// checkKeySet checks that rec holds the key set of key, which a client
// parses into keys it trusts.
func checkKeySet(t *testing.T, rec *httptest.ResponseRecorder, key answer.PublicKey) {
	t.Helper()
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("status %d, Content-Type %q: %s", rec.Code, rec.Header().Get("Content-Type"), rec.Body)
	}
	if _, err := answer.ParseKeySet(rec.Body.Bytes()); err != nil {
		t.Fatalf("ParseKeySet: %v: %s", err, rec.Body)
	}
	want, err := answer.MarshalKeySet(key)
	if err != nil {
		t.Fatal(err)
	}
	if rec.Body.String() != string(want) {
		t.Errorf("key set %s, want %s", rec.Body, want)
	}
}

// Over HTTPS the key set is served to anyone at the resource's host,
// with no token, and only to GET and HEAD; another host is refused.
func TestHTTPSHandlerServesTheAnswerKeys(t *testing.T) {
	key := testAnswerKey(t)
	h := newHTTPSHandlerWithKeys(t, key)
	checkKeySet(t, get(t, h, http.MethodGet, "dy.example.test", AnswerKeysPath, nil), key)
	if rec := get(t, h, http.MethodHead, "dy.example.test", AnswerKeysPath, nil); rec.Code != http.StatusOK {
		t.Errorf("HEAD: status %d", rec.Code)
	}
	if rec := get(t, h, http.MethodPost, "dy.example.test", AnswerKeysPath, nil); rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST: status %d, want 405", rec.Code)
	}
	if rec := get(t, h, http.MethodGet, "evil.example", AnswerKeysPath, nil); rec.Code != http.StatusForbidden {
		t.Errorf("a foreign Host: status %d, want 403", rec.Code)
	}
	want := []string{"/mcp", "/.well-known/oauth-protected-resource/mcp", AnswerKeysPath}
	if got := h.Paths(); !slices.Equal(got, want) {
		t.Errorf("Paths() = %q, want %q", got, want)
	}
}

// A broker with no signing key publishes no key set.
func TestHTTPSHandlerWithoutAnswerKeys(t *testing.T) {
	h := newHTTPSHandlerWithKeys(t)
	if rec := get(t, h, http.MethodGet, "dy.example.test", AnswerKeysPath, nil); rec.Code != http.StatusNotFound {
		t.Errorf("status %d, want 404", rec.Code)
	}
	if slices.Contains(h.Paths(), AnswerKeysPath) {
		t.Errorf("Paths() = %q lists the key set", h.Paths())
	}
}

// On the socket the key set is served to the owner's processes only, with
// a loopback Host.
func TestSocketServesTheAnswerKeys(t *testing.T) {
	key := testAnswerKey(t)
	s, err := NewServer(ServerOptions{Version: "test"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { CloseSessions(s) })
	h := NewSocketServer(s, SocketOptions{AnswerKeys: []answer.PublicKey{key}}).Handler
	me := local.Peer{UID: uint32(os.Geteuid()), PID: 1}        //nolint:gosec // a uid fits in 32 bits
	other := local.Peer{UID: uint32(os.Geteuid()) + 1, PID: 2} //nolint:gosec // a uid fits in 32 bits
	checkKeySet(t, get(t, h, http.MethodGet, "localhost", AnswerKeysPath, &me), key)
	for name, c := range map[string]struct {
		host string
		peer *local.Peer
	}{
		"no peer":        {"localhost", nil},
		"another user":   {"localhost", &other},
		"a foreign Host": {"evil.example", &me},
		"an empty Host":  {"", &me},
	} {
		if rec := get(t, h, http.MethodGet, c.host, AnswerKeysPath, c.peer); rec.Code != http.StatusForbidden {
			t.Errorf("%s: status %d, want 403", name, rec.Code)
		}
	}
	none := NewSocketServer(s, SocketOptions{}).Handler
	if rec := get(t, none, http.MethodGet, "localhost", AnswerKeysPath, &me); rec.Code != http.StatusNotFound {
		t.Errorf("with no keys: status %d, want 404", rec.Code)
	}
}
