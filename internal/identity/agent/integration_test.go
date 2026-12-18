//go:build integration

package agent

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	jose "github.com/go-jose/go-jose/v4"

	"github.com/marcelomatao/dispatchyard/internal/config"
)

// testAS is an OAuth authorization server for tests, on a loopback TLS
// listener: RFC 8414 metadata, a JWKS, and a token endpoint for the client
// credentials grant that puts the requested resource (RFC 8707) in the
// token's audience. It signs with keys made in the test.
type testAS struct {
	srv   *httptest.Server
	key   jose.JSONWebKey
	clock *fakeClock

	mu       sync.Mutex
	jwksHits int
}

func newTestAS(t *testing.T, clock *fakeClock) *testAS {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	as := &testAS{key: jose.JSONWebKey{Key: k, KeyID: "as-key-1", Algorithm: string(jose.ES256), Use: "sig"},
		clock: clock}
	mux := http.NewServeMux()
	as.srv = httptest.NewTLSServer(mux)
	t.Cleanup(as.srv.Close)
	mux.HandleFunc("GET /.well-known/oauth-authorization-server", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, map[string]any{
			"issuer":                as.issuer(),
			"jwks_uri":              as.issuer() + "/jwks",
			"token_endpoint":        as.issuer() + "/token",
			"grant_types_supported": []string{"client_credentials"},
		})
	})
	mux.HandleFunc("GET /jwks", func(w http.ResponseWriter, _ *http.Request) {
		as.mu.Lock()
		as.jwksHits++
		as.mu.Unlock()
		writeJSON(w, jose.JSONWebKeySet{Keys: []jose.JSONWebKey{as.key.Public()}})
	})
	mux.HandleFunc("POST /token", func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil || r.PostForm.Get("grant_type") != "client_credentials" {
			http.Error(w, `{"error":"invalid_request"}`, http.StatusBadRequest)
			return
		}
		writeJSON(w, map[string]any{
			"access_token": as.sign(t, as.key, r.PostForm.Get("client_id"), r.PostForm.Get("resource"),
				r.PostForm.Get("scope"), nil),
			"token_type": "Bearer",
			"expires_in": 300,
		})
	})
	return as
}

func (as *testAS) issuer() string { return as.srv.URL }

func (as *testAS) hits() int {
	as.mu.Lock()
	defer as.mu.Unlock()
	return as.jwksHits
}

// sign returns an access token from this server for client and resource,
// signed with key, with change applied to its claims.
func (as *testAS) sign(t *testing.T, key jose.JSONWebKey, client, resource, scope string,
	change func(map[string]any)) string {
	t.Helper()
	now := as.clock.Now()
	c := map[string]any{
		"iss": as.issuer(), "sub": client, "client_id": client, "aud": resource,
		"scope": scope, "iat": now.Unix(), "exp": now.Add(5 * time.Minute).Unix(),
		"jti": rand.Text(),
	}
	if change != nil {
		change(c)
	}
	return signToken(t, key, "at+jwt", c)
}

// token asks the server's token endpoint for a token, as an agent would.
func (as *testAS) token(t *testing.T, client, resource string) string {
	t.Helper()
	form := url.Values{"grant_type": {"client_credentials"}, "client_id": {client},
		"resource": {resource}, "scope": {ScopeAgent}}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, as.issuer()+"/token",
		strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := as.srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var body struct {
		AccessToken string `json:"access_token"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil || body.AccessToken == "" {
		t.Fatalf("token endpoint: %d, %v", resp.StatusCode, err)
	}
	return body.AccessToken
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

// broker is the MCP endpoint behind a Guard, on a loopback TLS listener.
type broker struct {
	srv      *httptest.Server
	resource string
	client   *http.Client
	seen     chan Identity
}

func newBroker(t *testing.T, as *testAS, clock *fakeClock, clients ...string) *broker {
	t.Helper()
	mux := http.NewServeMux()
	b := &broker{srv: httptest.NewTLSServer(mux), seen: make(chan Identity, 1)}
	t.Cleanup(b.srv.Close)
	b.resource = b.srv.URL + "/mcp"
	var agents []config.Agent
	for i, c := range clients {
		agents = append(agents, config.Agent{Name: c, Issuer: as.issuer(), ClientID: c,
			Owner: "owner-" + c, Customer: []string{"acme", "globex"}[i%2]})
	}
	g, err := New(Config{
		Resource:             b.resource,
		AuthorizationServers: []string{as.issuer()},
		Agents:               agents,
		HTTPClient:           as.srv.Client(),
		Now:                  clock.Now,
		Logger:               slog.New(slog.DiscardHandler),
	})
	if err != nil {
		t.Fatal(err)
	}
	mux.Handle("GET "+g.Metadata().Path(), g.Metadata())
	mux.Handle("/mcp", g.Wrap(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, _ := FromContext(r.Context())
		if r.Header.Get("Authorization") != "" {
			t.Error("the MCP handler sees the Authorization header")
		}
		b.seen <- id
		w.WriteHeader(http.StatusOK)
	})))
	b.client = b.srv.Client()
	return b
}

// answer is what the broker answered: its status and headers.
type answer struct {
	StatusCode int
	Header     http.Header
}

// call sends a request to the MCP endpoint at target (the resource when
// empty) with the Authorization headers given, and returns the answer.
func (b *broker) call(t *testing.T, target string, authorization ...string) answer {
	t.Helper()
	if target == "" {
		target = b.resource
	}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, target,
		strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range authorization {
		req.Header.Add("Authorization", a)
	}
	resp, err := b.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	return answer{StatusCode: resp.StatusCode, Header: resp.Header}
}

var resourceMetadataAttr = regexp.MustCompile(`resource_metadata="([^"]+)"`)

// TestIntegrationAgentFollowsTheChallenge walks the flow the MCP
// authorization spec gives: a request without a token gets 401 with the
// metadata URL, the metadata names the authorization server, the agent
// asks it for a token for the broker's resource, and the retry is let in
// with the agent's identity.
func TestIntegrationAgentFollowsTheChallenge(t *testing.T) {
	clock := newClock()
	as := newTestAS(t, clock)
	b := newBroker(t, as, clock, "build-bot", "review-bot")

	resp := b.call(t, "")
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("no token: status = %d, want 401", resp.StatusCode)
	}
	m := resourceMetadataAttr.FindStringSubmatch(resp.Header.Get("WWW-Authenticate"))
	if m == nil {
		t.Fatalf("WWW-Authenticate = %q has no resource_metadata", resp.Header.Get("WWW-Authenticate"))
	}

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, m[1], nil)
	if err != nil {
		t.Fatal(err)
	}
	mresp, err := b.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer mresp.Body.Close()
	var meta struct {
		Resource             string   `json:"resource"`
		AuthorizationServers []string `json:"authorization_servers"`
		ScopesSupported      []string `json:"scopes_supported"`
	}
	if err := json.NewDecoder(mresp.Body).Decode(&meta); err != nil {
		t.Fatal(err)
	}
	// RFC 9728 section 3.3: the resource must be the one the URL was built from.
	if meta.Resource != b.resource {
		t.Fatalf("metadata resource = %q, want %q", meta.Resource, b.resource)
	}
	if len(meta.AuthorizationServers) != 1 || meta.AuthorizationServers[0] != as.issuer() {
		t.Fatalf("authorization_servers = %q, want [%q]", meta.AuthorizationServers, as.issuer())
	}

	for _, c := range []struct{ client, customer string }{{"build-bot", "acme"}, {"review-bot", "globex"}} {
		tok := as.token(t, c.client, meta.Resource)
		if resp := b.call(t, "", "Bearer "+tok); resp.StatusCode != http.StatusOK {
			t.Fatalf("%s with a token: status = %d, want 200", c.client, resp.StatusCode)
		}
		id := <-b.seen
		if id.Agent != c.client || id.Owner != "owner-"+c.client || id.Customer != c.customer ||
			id.Issuer != as.issuer() || id.ClientID != c.client {
			t.Errorf("Identity = %+v, want agent %s of %s", id, c.client, c.customer)
		}
	}
	if n := as.hits(); n != 1 {
		t.Errorf("JWKS fetched %d times, want 1", n)
	}
}

// TestIntegrationRefusals covers each way a token must be turned away.
func TestIntegrationRefusals(t *testing.T) {
	clock := newClock()
	as := newTestAS(t, clock)
	evil := newTestAS(t, clock) // an authorization server the broker does not trust
	b := newBroker(t, as, clock, "build-bot")
	valid := func(t *testing.T) string { return as.token(t, "build-bot", b.resource) }

	stranger, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	unknownKey := jose.JSONWebKey{Key: stranger, KeyID: "not-in-the-jwks", Algorithm: string(jose.ES256)}
	sameKid := jose.JSONWebKey{Key: stranger, KeyID: as.key.KeyID, Algorithm: string(jose.ES256)}

	tests := []struct {
		name       string
		target     func(t *testing.T) string // nil for the resource
		auth       func(t *testing.T) []string
		wantStatus int
		wantError  string // the error attribute in WWW-Authenticate, "" for none
	}{
		{
			name:       "missing token",
			auth:       func(*testing.T) []string { return nil },
			wantStatus: http.StatusUnauthorized,
		},
		{
			name: "wrong audience",
			auth: func(t *testing.T) []string {
				return []string{"Bearer " + as.sign(t, as.key, "build-bot", b.srv.URL+"/other", ScopeAgent, nil)}
			},
			wantStatus: http.StatusUnauthorized, wantError: "invalid_token",
		},
		{
			name: "token issued for another service",
			auth: func(t *testing.T) []string {
				return []string{"Bearer " + as.token(t, "build-bot", "https://other-service.example.test/api")}
			},
			wantStatus: http.StatusUnauthorized, wantError: "invalid_token",
		},
		{
			name: "expired token",
			auth: func(t *testing.T) []string {
				tok := valid(t)
				clock.Add(5*time.Minute + clockSkew + time.Second)
				t.Cleanup(func() { clock.Add(-(5*time.Minute + clockSkew + time.Second)) })
				return []string{"Bearer " + tok}
			},
			wantStatus: http.StatusUnauthorized, wantError: "invalid_token",
		},
		{
			name: "wrong issuer",
			auth: func(t *testing.T) []string {
				return []string{"Bearer " + evil.sign(t, evil.key, "build-bot", b.resource, ScopeAgent, nil)}
			},
			wantStatus: http.StatusUnauthorized, wantError: "invalid_token",
		},
		{
			name: "trusted issuer named, signed by another key",
			auth: func(t *testing.T) []string {
				return []string{"Bearer " + as.sign(t, sameKid, "build-bot", b.resource, ScopeAgent, nil)}
			},
			wantStatus: http.StatusUnauthorized, wantError: "invalid_token",
		},
		{
			name: "unknown signing key",
			auth: func(t *testing.T) []string {
				return []string{"Bearer " + as.sign(t, unknownKey, "build-bot", b.resource, ScopeAgent, nil)}
			},
			wantStatus: http.StatusUnauthorized, wantError: "invalid_token",
		},
		{
			name: "alg none",
			auth: func(t *testing.T) []string {
				var c map[string]any
				mustUnsafeClaims(t, valid(t), &c)
				return []string{"Bearer " + unsignedToken(t,
					map[string]any{"alg": "none", "kid": as.key.KeyID, "typ": "at+jwt"}, c,
					func(string) []byte { return nil })}
			},
			wantStatus: http.StatusUnauthorized, wantError: "invalid_token",
		},
		{
			name: "HMAC keyed with the public key",
			auth: func(t *testing.T) []string {
				var c map[string]any
				mustUnsafeClaims(t, valid(t), &c)
				pub := as.key.Public()
				der, err := x509.MarshalPKIXPublicKey(pub.Key)
				if err != nil {
					t.Fatal(err)
				}
				return []string{"Bearer " + hmacToken(t, der, c)}
			},
			wantStatus: http.StatusUnauthorized, wantError: "invalid_token",
		},
		{
			name: "token in the query string is ignored",
			target: func(t *testing.T) string {
				return b.resource + "?access_token=" + url.QueryEscape(valid(t))
			},
			auth:       func(*testing.T) []string { return nil },
			wantStatus: http.StatusUnauthorized,
		},
		{
			name: "oversize token",
			auth: func(t *testing.T) []string {
				return []string{"Bearer " + as.sign(t, as.key, "build-bot", b.resource, ScopeAgent,
					func(c map[string]any) { c["pad"] = strings.Repeat("x", maxTokenBytes) })}
			},
			wantStatus: http.StatusUnauthorized, wantError: "invalid_token",
		},
		{
			name: "unregistered client",
			auth: func(t *testing.T) []string {
				return []string{"Bearer " + as.token(t, "stranger-bot", b.resource)}
			},
			wantStatus: http.StatusForbidden,
		},
		{
			name: "registered client from the wrong issuer",
			auth: func(t *testing.T) []string {
				return []string{"Bearer " + evil.token(t, "build-bot", b.resource)}
			},
			wantStatus: http.StatusUnauthorized, wantError: "invalid_token",
		},
		{
			name: "insufficient scope",
			auth: func(t *testing.T) []string {
				return []string{"Bearer " + as.sign(t, as.key, "build-bot", b.resource, "other:scope", nil)}
			},
			wantStatus: http.StatusForbidden, wantError: "insufficient_scope",
		},
		{
			name: "two Authorization headers",
			auth: func(t *testing.T) []string {
				tok := valid(t)
				return []string{"Bearer " + tok, "Bearer " + tok}
			},
			wantStatus: http.StatusBadRequest, wantError: "invalid_request",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			target := ""
			if tc.target != nil {
				target = tc.target(t)
			}
			resp := b.call(t, target, tc.auth(t)...)
			if resp.StatusCode != tc.wantStatus {
				t.Fatalf("status = %d, want %d", resp.StatusCode, tc.wantStatus)
			}
			select {
			case id := <-b.seen:
				t.Fatalf("the MCP handler was called, as %+v", id)
			default:
			}
			ch := resp.Header.Get("WWW-Authenticate")
			if tc.wantStatus == http.StatusUnauthorized && !resourceMetadataAttr.MatchString(ch) {
				t.Errorf("WWW-Authenticate = %q has no resource_metadata", ch)
			}
			if tc.wantError != "" && !strings.Contains(ch, `error="`+tc.wantError+`"`) {
				t.Errorf("WWW-Authenticate = %q, want error=%q", ch, tc.wantError)
			}
			if tc.wantError == "" && strings.Contains(ch, "error=") {
				t.Errorf("WWW-Authenticate = %q, want no error attribute", ch)
			}
		})
	}
	// A valid token still works after all of that.
	if resp := b.call(t, "", "Bearer "+valid(t)); resp.StatusCode != http.StatusOK {
		t.Fatalf("valid token: status = %d, want 200", resp.StatusCode)
	}
	<-b.seen
}

// mustUnsafeClaims reads raw's claims without checking them, to forge
// tokens from them.
func mustUnsafeClaims(t *testing.T, raw string, dst any) {
	t.Helper()
	parts := strings.Split(raw, ".")
	if len(parts) != 3 {
		t.Fatal("not a compact JWT")
	}
	b, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, dst); err != nil {
		t.Fatal(err)
	}
}
