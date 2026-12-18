package agent

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	jose "github.com/go-jose/go-jose/v4"

	"github.com/marcelomatao/dispatchyard/internal/config"
)

var testAgents = []config.Agent{
	{Name: "builder", Issuer: testIssuer, ClientID: "build-bot", Owner: "alice", Customer: "acme"},
	{Name: "reviewer", Issuer: testIssuer, ClientID: "review-bot", Owner: "bob", Customer: "globex"},
}

// guardFixture is a Guard in front of a handler that records what it got.
type guardFixture struct {
	h     http.Handler
	g     *Guard
	k1    jose.JSONWebKey
	clock *fakeClock
	logs  *bytes.Buffer
	got   *http.Request // the request the next handler saw, if any
}

func newGuardFixture(t *testing.T) *guardFixture {
	t.Helper()
	f := &guardFixture{k1: ecKey(t, "k1"), clock: newClock(), logs: &bytes.Buffer{}}
	as := newFakeAS()
	as.set(testIssuer+"/.well-known/oauth-authorization-server", http.StatusOK,
		asMetadata(testIssuer, testIssuer+"/jwks"))
	as.set(testIssuer+"/jwks", http.StatusOK, jwksOf(t, f.k1))
	g, err := New(Config{
		Resource:             testResource,
		AuthorizationServers: []string{testIssuer},
		Agents:               testAgents,
		HTTPClient:           &http.Client{Transport: as},
		Now:                  f.clock.Now,
		Logger:               slog.New(slog.NewTextHandler(f.logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
	})
	if err != nil {
		t.Fatal(err)
	}
	f.g = g
	f.h = g.Wrap(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.got = r
		w.WriteHeader(http.StatusNoContent)
	}))
	return f
}

func (f *guardFixture) do(t *testing.T, target string, authorization ...string) *httptest.ResponseRecorder {
	t.Helper()
	f.got = nil
	r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, target, strings.NewReader("{}"))
	for _, a := range authorization {
		r.Header.Add("Authorization", a)
	}
	rec := httptest.NewRecorder()
	f.h.ServeHTTP(rec, r)
	return rec
}

func (f *guardFixture) token(t *testing.T, change func(map[string]any)) string {
	t.Helper()
	c := goodClaims(f.clock.Now())
	if change != nil {
		change(c)
	}
	return signToken(t, f.k1, "at+jwt", c)
}

const metadataURL = "https://broker.example.test/.well-known/oauth-protected-resource/mcp"

func TestGuardLetsARegisteredAgentIn(t *testing.T) {
	f := newGuardFixture(t)
	for _, scheme := range []string{"Bearer", "bearer", "BEARER"} {
		t.Run(scheme, func(t *testing.T) {
			rec := f.do(t, testResource, scheme+" "+f.token(t, nil))
			if rec.Code != http.StatusNoContent || f.got == nil {
				t.Fatalf("status = %d, want 204 from the next handler; body %q", rec.Code, rec.Body)
			}
			id, ok := FromContext(f.got.Context())
			if !ok {
				t.Fatal("the next handler got no Identity")
			}
			want := Identity{
				Agent: "builder", Owner: "alice", Customer: "acme",
				Issuer: testIssuer, ClientID: "build-bot", Subject: "build-bot",
				Scopes:   []string{ScopeAgent, "other"},
				Expiry:   f.clock.Now().Add(5 * time.Minute),
				IssuedAt: f.clock.Now().Add(-time.Minute).Truncate(time.Second),
			}
			if id.Agent != want.Agent || id.Owner != want.Owner || id.Customer != want.Customer ||
				id.Issuer != want.Issuer || id.ClientID != want.ClientID || id.Subject != want.Subject ||
				!id.Expiry.Equal(want.Expiry) || !id.IssuedAt.Equal(want.IssuedAt) || strings.Join(id.Scopes, " ") != strings.Join(want.Scopes, " ") {
				t.Errorf("Identity =\n %+v\nwant\n %+v", id, want)
			}
			if h := f.got.Header.Get("Authorization"); h != "" {
				t.Errorf("the next handler still sees the Authorization header")
			}
		})
	}
}

// A token without iat says nothing of when it was issued, and the
// identity leaves IssuedAt zero rather than guess.
func TestGuardLeavesIssuedAtZeroWithoutIat(t *testing.T) {
	f := newGuardFixture(t)
	rec := f.do(t, testResource, "Bearer "+f.token(t, func(c map[string]any) { delete(c, "iat") }))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204", rec.Code)
	}
	if id, _ := FromContext(f.got.Context()); !id.IssuedAt.IsZero() {
		t.Errorf("IssuedAt = %v, want zero", id.IssuedAt)
	}
}

func TestGuardTellsAgentsApart(t *testing.T) {
	f := newGuardFixture(t)
	rec := f.do(t, testResource, "Bearer "+f.token(t, func(c map[string]any) { c["client_id"] = "review-bot" }))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204", rec.Code)
	}
	id, _ := FromContext(f.got.Context())
	if id.Agent != "reviewer" || id.Owner != "bob" || id.Customer != "globex" {
		t.Errorf("Identity = %+v, want the reviewer of globex", id)
	}
}

func TestGuardChallengesWithoutAToken(t *testing.T) {
	f := newGuardFixture(t)
	tests := []struct {
		name   string
		target string
		auth   []string
	}{
		{"no header", testResource, nil},
		{"another scheme", testResource, []string{"Basic YWxpY2U6cHc="}},
		{"token only in the query", testResource + "?access_token=" + f.token(t, nil), nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			rec := f.do(t, tc.target, tc.auth...)
			if rec.Code != http.StatusUnauthorized || f.got != nil {
				t.Fatalf("status = %d, want 401 and no call", rec.Code)
			}
			want := `Bearer resource_metadata="` + metadataURL + `", scope="` + ScopeAgent + `"`
			if got := rec.Header().Get("WWW-Authenticate"); got != want {
				t.Errorf("WWW-Authenticate = %q\nwant %q", got, want)
			}
		})
	}
}

func TestGuardRefusesABadToken(t *testing.T) {
	f := newGuardFixture(t)
	tests := []struct {
		name string
		auth string
	}{
		{"garbage", "Bearer not-a-token"},
		{"expired", "Bearer " + f.token(t, func(c map[string]any) {
			c["exp"] = f.clock.Now().Add(-time.Hour).Unix()
		})},
		{"wrong audience", "Bearer " + f.token(t, func(c map[string]any) { c["aud"] = "https://other.example.test" })},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			rec := f.do(t, testResource, tc.auth)
			if rec.Code != http.StatusUnauthorized || f.got != nil {
				t.Fatalf("status = %d, want 401 and no call", rec.Code)
			}
			ch := rec.Header().Get("WWW-Authenticate")
			for _, w := range []string{`Bearer error="invalid_token"`, `resource_metadata="` + metadataURL + `"`} {
				if !strings.Contains(ch, w) {
					t.Errorf("WWW-Authenticate = %q, want it to hold %q", ch, w)
				}
			}
		})
	}
}

func TestGuardRefusesAMalformedRequest(t *testing.T) {
	f := newGuardFixture(t)
	tok := f.token(t, nil)
	tests := []struct {
		name string
		auth []string
	}{
		{"two Authorization headers", []string{"Bearer " + tok, "Bearer " + tok}},
		{"bearer with no token", []string{"Bearer"}},
		{"bearer with an empty token", []string{"Bearer "}},
		{"bearer with two tokens", []string{"Bearer " + tok + " " + tok}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			rec := f.do(t, testResource, tc.auth...)
			if rec.Code != http.StatusBadRequest || f.got != nil {
				t.Fatalf("status = %d, want 400 and no call", rec.Code)
			}
			if ch := rec.Header().Get("WWW-Authenticate"); !strings.Contains(ch, `error="invalid_request"`) {
				t.Errorf("WWW-Authenticate = %q, want error=\"invalid_request\"", ch)
			}
		})
	}
}

func TestGuardRefusesAnUnregisteredClient(t *testing.T) {
	f := newGuardFixture(t)
	rec := f.do(t, testResource, "Bearer "+f.token(t, func(c map[string]any) { c["client_id"] = "stranger" }))
	if rec.Code != http.StatusForbidden || f.got != nil {
		t.Fatalf("status = %d, want 403 and no call", rec.Code)
	}
	if !strings.Contains(f.logs.String(), "stranger") {
		t.Errorf("the refusal is not logged with the client id:\n%s", f.logs)
	}
}

func TestGuardRefusesTooFewScopes(t *testing.T) {
	f := newGuardFixture(t)
	for name, change := range map[string]func(map[string]any){
		"other scopes": func(c map[string]any) { c["scope"] = "read write" },
		"no scope":     func(c map[string]any) { delete(c, "scope") },
	} {
		t.Run(name, func(t *testing.T) {
			rec := f.do(t, testResource, "Bearer "+f.token(t, change))
			if rec.Code != http.StatusForbidden || f.got != nil {
				t.Fatalf("status = %d, want 403 and no call", rec.Code)
			}
			want := `Bearer error="insufficient_scope", scope="` + ScopeAgent +
				`", resource_metadata="` + metadataURL + `"`
			if got := rec.Header().Get("WWW-Authenticate"); got != want {
				t.Errorf("WWW-Authenticate = %q\nwant %q", got, want)
			}
		})
	}
}

func TestGuardNeverLogsTheToken(t *testing.T) {
	f := newGuardFixture(t)
	tokens := []string{
		f.token(t, nil),
		f.token(t, func(c map[string]any) { c["client_id"] = "stranger" }),
		f.token(t, func(c map[string]any) { c["aud"] = "https://other.example.test" }),
		f.token(t, func(c map[string]any) { c["scope"] = "none" }),
	}
	for _, tok := range tokens {
		rec := f.do(t, testResource, "Bearer "+tok)
		for _, part := range strings.Split(tok, ".") {
			if strings.Contains(f.logs.String(), part) || strings.Contains(rec.Body.String(), part) ||
				strings.Contains(rec.Header().Get("WWW-Authenticate"), part) {
				t.Fatalf("a part of the token was logged or answered")
			}
		}
	}
}

func TestNewRefuses(t *testing.T) {
	good := Config{Resource: testResource, AuthorizationServers: []string{testIssuer}, Agents: testAgents}
	tests := []struct {
		name string
		cfg  func(Config) Config
	}{
		{"no resource", func(c Config) Config { c.Resource = ""; return c }},
		{"http resource", func(c Config) Config { c.Resource = "http://b.example.test"; return c }},
		{"no authorization server", func(c Config) Config { c.AuthorizationServers = nil; return c }},
		{"no agents", func(c Config) Config { c.Agents = nil; return c }},
		{"agent of an unknown issuer", func(c Config) Config {
			c.Agents = []config.Agent{{Name: "a", Issuer: "https://evil.example.test", ClientID: "c",
				Owner: "o", Customer: "k"}}
			return c
		}},
		{"one client twice", func(c Config) Config {
			c.Agents = []config.Agent{testAgents[0], testAgents[0]}
			c.Agents[1].Name = "copy"
			return c
		}},
	}
	if _, err := New(good); err != nil {
		t.Fatalf("New(good) error = %v", err)
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := New(tc.cfg(good)); err == nil {
				t.Error("New() error = nil, want an error")
			}
		})
	}
}

func TestFromContextWithoutIdentity(t *testing.T) {
	if _, ok := FromContext(t.Context()); ok {
		t.Error("FromContext() of a bare context reports an Identity")
	}
}
