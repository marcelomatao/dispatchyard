package oidc

import (
	"bytes"
	"crypto/rand"
	"crypto/rsa"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"
)

// visitProvider follows the provider's authorization endpoint at loc, as a
// browser would, and returns the broker path and query it sends the person
// back to.
func (ta *testAuth) visitProvider(loc string) string {
	ta.t.Helper()
	client := *ta.provider.srv.Client()
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	req, err := http.NewRequestWithContext(ta.t.Context(), http.MethodGet, loc, nil)
	if err != nil {
		ta.t.Fatal(err)
	}
	resp, err := client.Do(req)
	if err != nil {
		ta.t.Fatal(err)
	}
	defer resp.Body.Close()
	back, err := url.Parse(resp.Header.Get("Location"))
	if err != nil || resp.StatusCode != http.StatusFound {
		ta.t.Fatalf("the provider answered %d %q, want a redirect: %v", resp.StatusCode, back, err)
	}
	if got := back.Scheme + "://" + back.Host + back.Path; got != testPublicURL+CallbackPath {
		ta.t.Fatalf("the provider sent the person to %s, want the callback", got)
	}
	return back.RequestURI()
}

// startLogin starts a sign-in at target and returns the callback the
// provider sends the person back to, and the login cookie.
func (ta *testAuth) startLogin(target string) (string, *http.Cookie) {
	ta.t.Helper()
	resp := ta.get(target)
	if resp.StatusCode != http.StatusFound {
		ta.t.Fatalf("GET %s = %d, want 302", target, resp.StatusCode)
	}
	return ta.visitProvider(resp.Header.Get("Location")), cookie(ta.t, resp, loginCookie)
}

// signIn signs a person in and returns the session cookie.
func (ta *testAuth) signIn() *http.Cookie {
	ta.t.Helper()
	callback, login := ta.startLogin(LoginPath)
	resp := ta.get(callback, login)
	if resp.StatusCode != http.StatusSeeOther {
		ta.t.Fatalf("GET %s = %d, want 303:\n%s", CallbackPath, resp.StatusCode, resp.Body)
	}
	return cookie(ta.t, resp, sessionCookie)
}

func TestCallbackStartsASession(t *testing.T) {
	ta := newTestAuth(t)
	var logged bytes.Buffer
	ta.auth.log = slog.New(slog.NewTextHandler(&logged, nil))
	callback, login := ta.startLogin("/auth/login?return=%2Fboard%2Fagents")
	ta.clock.Advance(30 * time.Second) // the person types their password
	received := ta.clock.Now()
	resp := ta.get(callback, login)

	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/board/agents" {
		t.Fatalf("callback = %d to %q, want 303 to /board/agents:\n%s",
			resp.StatusCode, resp.Header.Get("Location"), resp.Body)
	}
	for _, h := range []string{"Cache-Control: no-store", "Referrer-Policy: no-referrer"} {
		k, v, _ := strings.Cut(h, ": ")
		if resp.Header.Get(k) != v {
			t.Errorf("%s = %q, want %q", k, resp.Header.Get(k), v)
		}
	}
	sc := cookie(t, resp, sessionCookie)
	checkHostCookie(t, sc)
	if sc.MaxAge != int(DefaultAbsoluteTimeout/time.Second) {
		t.Errorf("session cookie Max-Age = %d, want the absolute lifetime", sc.MaxAge)
	}
	if lc := cookie(t, resp, loginCookie); lc.MaxAge >= 0 || lc.Value != "" {
		t.Errorf("the login cookie is not deleted: %+v", lc)
	}

	s, err := ta.store.Session(t.Context(), storeKey(sc.Value))
	if err != nil {
		t.Fatalf("no session is stored under the cookie: %v", err)
	}
	want := Session{
		Subject: "person-1", Issuer: ta.provider.issuer(), Email: "ada@example.test",
		EmailVerified: true, Groups: []string{"operators"},
		AuthTime: received, Created: received, LastSeen: received,
		ExpiresAt: received.Add(DefaultIdleTimeout),
	}
	if s.Subject != want.Subject || s.Issuer != want.Issuer || s.Email != want.Email ||
		s.EmailVerified != want.EmailVerified || !slices.Equal(s.Groups, want.Groups) ||
		!s.AuthTime.Equal(want.AuthTime) || !s.Created.Equal(want.Created) ||
		!s.LastSeen.Equal(want.LastSeen) || !s.ExpiresAt.Equal(want.ExpiresAt) {
		t.Errorf("session =\n %+v\nwant\n %+v", s, want)
	}

	u, _ := url.Parse(callback)
	for _, secret := range []string{testAccessToken, "xyzzy", u.Query().Get("code"),
		u.Query().Get("state"), login.Value, sc.Value, "ada@example.test", "person-1"} {
		if strings.Contains(logged.String(), secret) {
			t.Errorf("the log holds %q:\n%s", secret, logged.String())
		}
	}
	if !strings.Contains(logged.String(), "signed in") {
		t.Errorf("the log does not record the sign-in:\n%s", logged.String())
	}
}

func TestCallbackKeepsTheProvidersAuthTime(t *testing.T) {
	tests := []struct {
		name     string
		authTime time.Duration // from now; 0 means no claim
		want     time.Duration
	}{
		{name: "an earlier sign-in", authTime: -5 * time.Minute, want: -5 * time.Minute},
		{name: "a sign-in in the future is the time of receipt", authTime: time.Hour, want: 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ta := newTestAuth(t)
			ta.provider.claims = func(c map[string]any) {
				c["auth_time"] = ta.clock.Now().Add(tc.authTime).Unix()
			}
			sc := ta.signIn()
			s, err := ta.store.Session(t.Context(), storeKey(sc.Value))
			if err != nil {
				t.Fatal(err)
			}
			if want := ta.clock.Now().Add(tc.want); !s.AuthTime.Equal(want) {
				t.Errorf("AuthTime = %v, want %v", s.AuthTime, want)
			}
		})
	}
}

func TestCallbackReadsEmailVerifiedAsAString(t *testing.T) {
	ta := newTestAuth(t)
	ta.provider.claims = func(c map[string]any) { c["email_verified"] = "true" }
	s, err := ta.store.Session(t.Context(), storeKey(ta.signIn().Value))
	if err != nil || !s.EmailVerified {
		t.Errorf("EmailVerified = %v (%v), want true", s.EmailVerified, err)
	}
}

// TestCallbackRefuses is the table of callbacks that must not sign anyone
// in. Each one shows fixed text, never what the provider or the request
// sent, and sets no session cookie.
func TestCallbackRefuses(t *testing.T) {
	otherKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name       string
		setup      func(ta *testAuth)
		login      string // where the sign-in starts; "" is /auth/login
		edit       func(ta *testAuth, q url.Values, login *http.Cookie) *http.Cookie
		wantStatus int
	}{
		{
			name: "a tampered state",
			edit: func(_ *testAuth, q url.Values, c *http.Cookie) *http.Cookie {
				q.Set("state", q.Get("state")+"x")
				return c
			},
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "no login cookie",
			edit:       func(*testAuth, url.Values, *http.Cookie) *http.Cookie { return nil },
			wantStatus: http.StatusBadRequest,
		},
		{
			name: "another browser's login cookie",
			edit: func(ta *testAuth, _ url.Values, _ *http.Cookie) *http.Cookie {
				_, other := ta.startLogin(LoginPath)
				return other
			},
			wantStatus: http.StatusBadRequest,
		},
		{
			name: "a sign-in that took too long",
			edit: func(ta *testAuth, _ url.Values, c *http.Cookie) *http.Cookie {
				ta.clock.Advance(10 * time.Minute)
				return c
			},
			wantStatus: http.StatusBadRequest,
		},
		{
			name: "an error from the provider",
			edit: func(_ *testAuth, q url.Values, c *http.Cookie) *http.Cookie {
				q.Del("code")
				q.Set("error", "access_denied")
				q.Set("error_description", "<script>alert(1)</script>")
				return c
			},
			wantStatus: http.StatusForbidden,
		},
		{
			name: "no code",
			edit: func(_ *testAuth, q url.Values, c *http.Cookie) *http.Cookie {
				q.Del("code")
				return c
			},
			wantStatus: http.StatusBadRequest,
		},
		{
			name: "a code the provider does not know",
			edit: func(_ *testAuth, q url.Values, c *http.Cookie) *http.Cookie {
				q.Set("code", "<b>made-up</b>")
				return c
			},
			wantStatus: http.StatusBadRequest,
		},
		{
			name: "a changed login cookie",
			edit: func(_ *testAuth, _ url.Values, c *http.Cookie) *http.Cookie {
				b := []byte(c.Value)
				b[len(b)/2] ^= 'A' ^ 'B'
				return &http.Cookie{Name: c.Name, Value: string(b)}
			},
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "the token endpoint fails",
			setup:      func(ta *testAuth) { ta.provider.tokenStatus = http.StatusInternalServerError },
			wantStatus: http.StatusBadGateway,
		},
		{
			name:       "no ID token",
			setup:      func(ta *testAuth) { ta.provider.noIDToken = true },
			wantStatus: http.StatusBadGateway,
		},
		{
			name:       "an ID token signed with another key",
			setup:      func(ta *testAuth) { ta.provider.signKey = otherKey },
			wantStatus: http.StatusForbidden,
		},
		{
			name:       "another nonce",
			setup:      claim("nonce", "not-the-nonce"),
			wantStatus: http.StatusForbidden,
		},
		{
			name:       "no nonce",
			setup:      func(ta *testAuth) { ta.provider.claims = func(c map[string]any) { delete(c, "nonce") } },
			wantStatus: http.StatusForbidden,
		},
		{
			name:       "no subject",
			setup:      func(ta *testAuth) { ta.provider.claims = func(c map[string]any) { delete(c, "sub") } },
			wantStatus: http.StatusForbidden,
		},
		{
			name:       "another audience",
			setup:      claim("aud", "another-client"),
			wantStatus: http.StatusForbidden,
		},
		{
			name:       "several audiences, not authorized for the broker",
			setup:      claim("aud", []string{testClientID, "another-client"}),
			wantStatus: http.StatusForbidden,
		},
		{
			name:       "another issuer",
			setup:      claim("iss", "https://evil.example"),
			wantStatus: http.StatusForbidden,
		},
		{
			name: "an expired ID token",
			setup: func(ta *testAuth) {
				ta.provider.claims = func(c map[string]any) { c["exp"] = ta.clock.Now().Add(-time.Minute).Unix() }
			},
			wantStatus: http.StatusForbidden,
		},
		{
			name:       "groups that are not a list of strings",
			setup:      claim("groups", map[string]any{"a": 1}),
			wantStatus: http.StatusForbidden,
		},
		{
			name:  "a fresh sign-in asked for and an old one given",
			login: "/auth/login?max_age=60",
			setup: func(ta *testAuth) {
				ta.provider.claims = func(c map[string]any) {
					c["auth_time"] = ta.clock.Now().Add(-time.Hour).Unix()
				}
			},
			wantStatus: http.StatusForbidden,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ta := newTestAuth(t)
			if tc.setup != nil {
				tc.setup(ta)
			}
			login := tc.login
			if login == "" {
				login = LoginPath
			}
			callback, lc := ta.startLogin(login)
			u, err := url.Parse(callback)
			if err != nil {
				t.Fatal(err)
			}
			q := u.Query()
			if tc.edit != nil {
				lc = tc.edit(ta, q, lc)
			}
			u.RawQuery = q.Encode()
			var cookies []*http.Cookie
			if lc != nil {
				cookies = append(cookies, lc)
			}
			resp := ta.get(u.RequestURI(), cookies...)
			if resp.StatusCode != tc.wantStatus {
				t.Errorf("callback = %d, want %d:\n%s", resp.StatusCode, tc.wantStatus, resp.Body)
			}
			for _, c := range resp.Cookies() {
				if c.Name == sessionCookie {
					t.Errorf("a refused callback sets a session cookie")
				}
			}
			if strings.Contains(resp.Body, "<script>") || strings.Contains(resp.Body, "made-up") {
				t.Errorf("the page shows what the request sent:\n%s", resp.Body)
			}
			if !strings.Contains(resp.Body, `href="/auth/login"`) {
				t.Errorf("the page has no way to sign in again:\n%s", resp.Body)
			}
		})
	}
}

// claim returns a setup that sets one claim of each ID token.
func claim(name string, v any) func(*testAuth) {
	return func(ta *testAuth) {
		ta.provider.claims = func(c map[string]any) { c[name] = v }
	}
}

func TestCallbackWithSeveralAudiencesAuthorizedForTheBroker(t *testing.T) {
	ta := newTestAuth(t)
	ta.provider.claims = func(c map[string]any) {
		c["aud"], c["azp"] = []string{testClientID, "another-client"}, testClientID
	}
	ta.signIn()
}

// TestCallbackWorksOnce checks that a callback replayed, with its login
// cookie, signs no one in, and that a refused state uses the sign-in up.
func TestCallbackWorksOnce(t *testing.T) {
	ta := newTestAuth(t)
	callback, login := ta.startLogin(LoginPath)
	if resp := ta.get(callback, login); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("first callback = %d, want 303", resp.StatusCode)
	}
	if resp := ta.get(callback, login); resp.StatusCode != http.StatusBadRequest {
		t.Errorf("replayed callback = %d, want 400", resp.StatusCode)
	}

	callback, login = ta.startLogin(LoginPath)
	u, _ := url.Parse(callback)
	q := u.Query()
	q.Set("state", "tampered")
	u.RawQuery = q.Encode()
	if resp := ta.get(u.RequestURI(), login); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("tampered callback = %d, want 400", resp.StatusCode)
	}
	// A forged callback cannot end the person's own sign-in.
	if resp := ta.get(callback, login); resp.StatusCode != http.StatusSeeOther {
		t.Errorf("the genuine callback after a tampered one = %d, want 303", resp.StatusCode)
	}
}

// TestCallbackOnAnotherBroker checks that a sign-in started on one broker
// finishes on another with the same login key, as behind a load balancer,
// and not on one with another key, as after a restart with no key set.
func TestCallbackOnAnotherBroker(t *testing.T) {
	key := make([]byte, 32)
	_, _ = rand.Read(key)
	first, second := newTestAuth(t), newTestAuth(t)
	for _, ta := range []*testAuth{first, second} {
		s, err := newLoginSealer(key)
		if err != nil {
			t.Fatal(err)
		}
		ta.auth.logins = s
	}
	// Both brokers trust the first one's provider.
	second.auth.oauth, second.auth.verifier = first.auth.oauth, first.auth.verifier
	second.auth.client = first.auth.client

	callback, login := first.startLogin(LoginPath)
	if resp := second.get(callback, login); resp.StatusCode != http.StatusSeeOther {
		t.Errorf("callback on the other broker = %d, want 303:\n%s", resp.StatusCode, resp.Body)
	}

	restarted := newTestAuth(t)
	restarted.auth.oauth, restarted.auth.verifier = first.auth.oauth, first.auth.verifier
	restarted.auth.client = first.auth.client
	callback, login = first.startLogin(LoginPath)
	if resp := restarted.get(callback, login); resp.StatusCode != http.StatusBadRequest {
		t.Errorf("callback on a broker with another key = %d, want 400", resp.StatusCode)
	}
}

// TestCallbackReplacesTheSession checks that signing in gives a new session
// id and ends the one the browser had, so an id planted before the sign-in
// is worth nothing after it.
func TestCallbackReplacesTheSession(t *testing.T) {
	ta := newTestAuth(t)
	first := ta.signIn()
	callback, login := ta.startLogin(LoginPath)
	resp := ta.get(callback, login, first)
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("callback = %d, want 303", resp.StatusCode)
	}
	second := cookie(t, resp, sessionCookie)
	if second.Value == first.Value {
		t.Fatal("signing in again kept the session id")
	}
	if _, err := ta.store.Session(t.Context(), storeKey(first.Value)); err == nil {
		t.Error("the session from before the sign-in still exists")
	}
}

func TestCallbackWhenTheStoreIsFull(t *testing.T) {
	ta := newTestAuth(t)
	ta.store.maxEntries = 1
	ta.signIn()
	callback, login := ta.startLogin(LoginPath)
	if resp := ta.get(callback, login); resp.StatusCode != http.StatusServiceUnavailable {
		t.Errorf("callback with the store full = %d, want 503", resp.StatusCode)
	}
}

// Each session gets its own random form token, which is not the session
// id, so a page's forms can carry it without the cookie's value.
func TestCallbackGivesEachSessionAFormToken(t *testing.T) {
	ta := newTestAuth(t)
	var tokens []string
	for range 2 {
		sc := ta.signIn()
		s, err := ta.store.Session(t.Context(), storeKey(sc.Value))
		if err != nil {
			t.Fatal(err)
		}
		if len(s.FormToken) < 43 || s.FormToken == sc.Value || slices.Contains(tokens, s.FormToken) {
			t.Errorf("FormToken = %q, want a new random value of 32 bytes, not the session id", s.FormToken)
		}
		tokens = append(tokens, s.FormToken)
	}
}
