package oidc

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

// testAuth is an Auth wired to a fake provider, with its own clock and
// store, and the mux its routes are on.
type testAuth struct {
	t        *testing.T
	auth     *Auth
	provider *fakeProvider
	clock    *fakeClock
	store    *MemoryStore
	mux      *http.ServeMux
}

func newTestAuth(t *testing.T) *testAuth {
	t.Helper()
	clock := newFakeClock()
	p := newFakeProvider(t, clock.Now)
	store := NewMemoryStore(clock.Now)
	a, err := New(t.Context(), Config{
		Issuer: p.issuer(), ClientID: testClientID, ClientSecret: testClientSecret,
		PublicURL: testPublicURL, Store: store, HTTPClient: p.srv.Client(), Now: clock.Now,
	})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	mux := http.NewServeMux()
	a.Register(mux)
	return &testAuth{t: t, auth: a, provider: p, clock: clock, store: store, mux: mux}
}

// reply is what the broker answered.
type reply struct {
	StatusCode int
	Header     http.Header
	Body       string
}

// Cookies returns the cookies the reply sets.
func (r reply) Cookies() []*http.Cookie {
	return (&http.Response{Header: r.Header}).Cookies()
}

// get sends a GET for target to the broker's mux with cookies.
func (ta *testAuth) get(target string, cookies ...*http.Cookie) reply {
	return ta.do(http.MethodGet, target, cookies...)
}

// do sends a request for target to the broker's mux with cookies.
func (ta *testAuth) do(method, target string, cookies ...*http.Cookie) reply {
	req := httptest.NewRequestWithContext(ta.t.Context(), method, testPublicURL+target, nil)
	for _, c := range cookies {
		req.AddCookie(c)
	}
	rec := httptest.NewRecorder()
	ta.mux.ServeHTTP(rec, req)
	return reply{StatusCode: rec.Code, Header: rec.Header(), Body: rec.Body.String()}
}

// cookie returns the cookie called name that resp sets, or fails.
func cookie(t *testing.T, resp reply, name string) *http.Cookie {
	t.Helper()
	for _, c := range resp.Cookies() {
		if c.Name == name {
			return c
		}
	}
	t.Fatalf("the response sets no %s cookie; it sets %v", name, resp.Cookies())
	return nil
}

func TestLoginRedirectsToTheProvider(t *testing.T) {
	ta := newTestAuth(t)
	resp := ta.get("/auth/login?return=%2Fboard%2Fblockers%3Flevel%3DC")
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("GET /auth/login = %d, want 302", resp.StatusCode)
	}
	if got := resp.Header.Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", got)
	}
	loc, err := url.Parse(resp.Header.Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	if got := loc.Scheme + "://" + loc.Host + loc.Path; got != ta.provider.issuer()+"/auth" {
		t.Errorf("redirected to %s, want the provider's authorization endpoint", got)
	}
	q := loc.Query()
	checks := map[string]string{
		"client_id":             testClientID,
		"redirect_uri":          testPublicURL + "/auth/callback",
		"response_type":         "code",
		"code_challenge_method": "S256",
	}
	for k, want := range checks {
		if got := q.Get(k); got != want {
			t.Errorf("%s = %q, want %q", k, got, want)
		}
	}
	if scope := q.Get("scope"); !strings.Contains(" "+scope+" ", " openid ") {
		t.Errorf("scope = %q, want it to hold openid", scope)
	}
	for _, k := range []string{"state", "nonce", "code_challenge"} {
		if len(q.Get(k)) < 43 {
			t.Errorf("%s = %q, want at least 256 bits", k, q.Get(k))
		}
	}
	if q.Get("state") == q.Get("nonce") {
		t.Error("state and nonce are the same value")
	}
	for _, k := range []string{"max_age", "prompt", "client_secret", "code_verifier"} {
		if q.Has(k) {
			t.Errorf("the authorization URL has %s, want none", k)
		}
	}

	c := cookie(t, resp, "__Host-dispatchyard_login")
	checkHostCookie(t, c)
	if c.Value == q.Get("state") {
		t.Error("the login cookie holds the state sent to the provider")
	}
	l, err := ta.auth.logins.open(c.Value, ta.clock.Now())
	if err != nil {
		t.Fatalf("the login cookie does not hold the sign-in under way: %v", err)
	}
	if l.State != q.Get("state") || l.Nonce != q.Get("nonce") || l.ReturnTo != "/board/blockers?level=C" {
		t.Errorf("stored sign-in = %+v, does not match the request", l)
	}
	if want := ta.clock.Now().Add(10 * time.Minute); !l.ExpiresAt.Equal(want) {
		t.Errorf("the sign-in expires at %v, want %v", l.ExpiresAt, want)
	}
}

// checkHostCookie checks the attributes every cookie of the package has.
func checkHostCookie(t *testing.T, c *http.Cookie) {
	t.Helper()
	if !strings.HasPrefix(c.Name, "__Host-") || !c.Secure || !c.HttpOnly ||
		c.SameSite != http.SameSiteLaxMode || c.Path != "/" || c.Domain != "" {
		t.Errorf("cookie %s = %+v, want __Host-, Secure, HttpOnly, SameSite=Lax, Path=/, no Domain",
			c.Name, c)
	}
}

func TestLoginAsksForAFreshSignIn(t *testing.T) {
	ta := newTestAuth(t)
	resp := ta.get("/auth/login?max_age=300")
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("GET /auth/login = %d, want 302", resp.StatusCode)
	}
	loc, err := url.Parse(resp.Header.Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	if got := loc.Query().Get("max_age"); got != "300" {
		t.Errorf("max_age = %q, want 300", got)
	}
	if got := loc.Query().Get("prompt"); got != "login" {
		t.Errorf("prompt = %q, want login", got)
	}
}

func TestLoginRefusesABadMaxAge(t *testing.T) {
	ta := newTestAuth(t)
	for _, v := range []string{"abc", "-1", "0", "1.5", "86401", "99999999999999999999"} {
		if resp := ta.get("/auth/login?max_age=" + v); resp.StatusCode != http.StatusBadRequest {
			t.Errorf("max_age=%s: status %d, want 400", v, resp.StatusCode)
		}
	}
}

// TestLoginHoldsNothingOnTheServer checks that sign-ins started and never
// finished, however many, keep no one out: each starts with nothing kept
// on the server, and a person can still sign in after them.
func TestLoginHoldsNothingOnTheServer(t *testing.T) {
	ta := newTestAuth(t)
	ta.store.maxEntries = 1
	for i := range 50 {
		if resp := ta.get(LoginPath); resp.StatusCode != http.StatusFound {
			t.Fatalf("GET %s number %d = %d, want 302", LoginPath, i+1, resp.StatusCode)
		}
	}
	if n := len(ta.store.sessions); n != 0 {
		t.Errorf("the store holds %d entries after sign-ins that never finished, want 0", n)
	}
	ta.signIn()
}

// TestSafeReturn checks that the page to return to after signing in can only
// be a path on the broker itself, so the sign-in cannot be used to send
// someone to another site.
func TestSafeReturn(t *testing.T) {
	tests := []struct{ in, want string }{
		{"", "/board"},
		{"/board", "/board"},
		{"/board/blockers?level=C", "/board/blockers?level=C"},
		{"/board/%2F%2Fx", "/board/%2F%2Fx"},
		{"//evil.example", "/board"},
		{"///evil.example", "/board"},
		{`/\evil.example`, "/board"},
		{`/board\..\x`, "/board"},
		{"https://evil.example/board", "/board"},
		{"https:/evil.example", "/board"},
		{"javascript:alert(1)", "/board"},
		{"board", "/board"},
		{"/board\r\nSet-Cookie: x=y", "/board"},
		{"/board\tx", "/board"},
		{"/auth/login", "/board"},
		{"/auth/logout", "/board"},
		{"/" + strings.Repeat("a", 2048), "/board"},
	}
	for _, tc := range tests {
		if got := safeReturn(tc.in); got != tc.want {
			t.Errorf("safeReturn(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}
