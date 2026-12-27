package oidc

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

// guard puts a handler behind guard on the test mux at /board/, answering with
// who the session names.
func (ta *testAuth) guard(guard func(http.Handler) http.Handler) {
	ta.mux.Handle("/board/", guard(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s, ok := SessionFrom(r.Context())
		if !ok {
			http.Error(w, "no session in the context", http.StatusInternalServerError)
			return
		}
		fmt.Fprintf(w, "hello %s", s.Subject)
	})))
}

func TestRequireSignIn(t *testing.T) {
	ta := newTestAuth(t)
	ta.guard(ta.auth.RequireSignIn)

	resp := ta.get("/board/blockers?level=C")
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("GET without a session = %d, want 303", resp.StatusCode)
	}
	if got, want := resp.Header.Get("Location"), LoginURL("/board/blockers?level=C", 0); got != want {
		t.Errorf("sent to %q, want %q", got, want)
	}
	if resp := ta.do(http.MethodPost, "/board/answer"); resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("POST without a session = %d, want 401", resp.StatusCode)
	}
	bogus := &http.Cookie{Name: sessionCookie, Value: newID()}
	if resp := ta.get("/board/", bogus); resp.StatusCode != http.StatusSeeOther {
		t.Errorf("GET with an unknown session id = %d, want 303", resp.StatusCode)
	}

	sc := ta.signIn()
	ta.clock.Advance(time.Minute)
	resp = ta.get("/board/", sc)
	if resp.StatusCode != http.StatusOK || resp.Body != "hello person-1" {
		t.Fatalf("GET with a session = %d %q, want 200 hello person-1", resp.StatusCode, resp.Body)
	}
	s, err := ta.store.Session(t.Context(), storeKey(sc.Value))
	if err != nil {
		t.Fatal(err)
	}
	if !s.LastSeen.Equal(ta.clock.Now()) || !s.ExpiresAt.Equal(ta.clock.Now().Add(DefaultIdleTimeout)) {
		t.Errorf("the session was not marked used: %+v", s)
	}
}

func TestSessionsEnd(t *testing.T) {
	t.Run("unused for the idle lifetime", func(t *testing.T) {
		ta := newTestAuth(t)
		ta.guard(ta.auth.RequireSignIn)
		sc := ta.signIn()
		ta.clock.Advance(DefaultIdleTimeout - time.Second)
		if resp := ta.get("/board/", sc); resp.StatusCode != http.StatusOK {
			t.Fatalf("GET just before the idle end = %d, want 200", resp.StatusCode)
		}
		ta.clock.Advance(DefaultIdleTimeout)
		if resp := ta.get("/board/", sc); resp.StatusCode != http.StatusSeeOther {
			t.Errorf("GET after the idle end = %d, want 303", resp.StatusCode)
		}
	})
	t.Run("at the absolute lifetime, however used", func(t *testing.T) {
		ta := newTestAuth(t)
		ta.guard(ta.auth.RequireSignIn)
		sc := ta.signIn()
		for elapsed := time.Duration(0); elapsed < DefaultAbsoluteTimeout-time.Hour; elapsed += time.Hour {
			ta.clock.Advance(time.Hour)
			if resp := ta.get("/board/", sc); resp.StatusCode != http.StatusOK {
				t.Fatalf("GET %v after sign-in = %d, want 200", elapsed+time.Hour, resp.StatusCode)
			}
		}
		ta.clock.Advance(time.Hour)
		if resp := ta.get("/board/", sc); resp.StatusCode != http.StatusSeeOther {
			t.Errorf("GET at the absolute end = %d, want 303", resp.StatusCode)
		}
	})
}

// An event stream is let in by a live session, whose end it is told, without
// counting as use of it, and is answered 401 once the session ended.
func TestAnEventStreamDoesNotKeepASession(t *testing.T) {
	ta := newTestAuth(t)
	var ends time.Time
	ta.mux.Handle("/board/", ta.auth.RequireSignIn(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		s, _ := SessionFrom(r.Context())
		ends = s.ExpiresAt
	})))
	sc := ta.signIn()
	stream := func() int {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, testPublicURL+"/board/live", nil)
		req.Header.Set("Accept", "text/event-stream")
		req.AddCookie(sc)
		rec := httptest.NewRecorder()
		ta.mux.ServeHTTP(rec, req)
		return rec.Code
	}
	want := ta.clock.Now().Add(DefaultIdleTimeout)
	ta.clock.Advance(DefaultIdleTimeout - time.Second)
	if code := stream(); code != http.StatusOK || !ends.Equal(want) {
		t.Errorf("a stream just before the idle end = %d, session until %v; want 200, until %v", code, ends, want)
	}
	ta.clock.Advance(time.Second)
	if code := stream(); code != http.StatusUnauthorized {
		t.Errorf("a stream at the idle end = %d, want 401", code)
	}
}

func TestRequireFreshSignIn(t *testing.T) {
	ta := newTestAuth(t)
	ta.guard(func(h http.Handler) http.Handler { return ta.auth.RequireFreshSignIn(5*time.Minute, h) })
	sc := ta.signIn()
	if resp := ta.get("/board/answer", sc); resp.StatusCode != http.StatusOK {
		t.Fatalf("GET right after signing in = %d, want 200", resp.StatusCode)
	}

	ta.clock.Advance(10 * time.Minute)
	resp := ta.get("/board/answer?blocker=7", sc)
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("GET with an old sign-in = %d, want 303", resp.StatusCode)
	}
	loc := resp.Header.Get("Location")
	if want := LoginURL("/board/answer?blocker=7", 5*time.Minute); loc != want {
		t.Errorf("sent to %q, want %q", loc, want)
	}
	if resp := ta.do(http.MethodPost, "/board/answer", sc); resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("POST with an old sign-in = %d, want 401", resp.StatusCode)
	}

	// Sign in again where it sent us: the provider is asked for a fresh
	// sign-in, and the new session passes.
	ta.provider.claims = func(c map[string]any) { c["auth_time"] = ta.clock.Now().Unix() }
	callback, login := ta.startLogin(loc)
	back := ta.get(callback, login, sc)
	if back.StatusCode != http.StatusSeeOther || back.Header.Get("Location") != "/board/answer?blocker=7" {
		t.Fatalf("callback = %d to %q", back.StatusCode, back.Header.Get("Location"))
	}
	fresh := cookie(t, back, sessionCookie)
	if resp := ta.get("/board/answer", fresh); resp.StatusCode != http.StatusOK {
		t.Errorf("GET after a fresh sign-in = %d, want 200", resp.StatusCode)
	}
}

func TestFreshSignInAsksTheProvider(t *testing.T) {
	ta := newTestAuth(t)
	resp := ta.get(LoginURL("/board/answer", 5*time.Minute))
	loc, err := url.Parse(resp.Header.Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	if q := loc.Query(); q.Get("max_age") != "300" || q.Get("prompt") != "login" {
		t.Errorf("the provider is asked %q, want max_age=300 and prompt=login", loc.RawQuery)
	}
}

func TestLogout(t *testing.T) {
	ta := newTestAuth(t)
	ta.guard(ta.auth.RequireSignIn)
	sc := ta.signIn()

	if resp := ta.get(LogoutPath, sc); resp.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("GET %s = %d, want 405: signing out takes a POST", LogoutPath, resp.StatusCode)
	}
	resp := ta.postForm(LogoutPath, url.Values{"token": {ta.formToken(sc)}}, sc)
	if resp.StatusCode != http.StatusOK || !strings.Contains(resp.Body, msgSignedOut) {
		t.Fatalf("POST %s = %d:\n%s", LogoutPath, resp.StatusCode, resp.Body)
	}
	if c := cookie(t, resp, sessionCookie); c.MaxAge >= 0 || c.Value != "" {
		t.Errorf("the session cookie is not deleted: %+v", c)
	}
	if _, err := ta.store.Session(t.Context(), storeKey(sc.Value)); err == nil {
		t.Error("the session still exists on the server")
	}
	if resp := ta.get("/board/", sc); resp.StatusCode != http.StatusSeeOther {
		t.Errorf("GET with the old cookie after sign-out = %d, want 303", resp.StatusCode)
	}
	if resp := ta.do(http.MethodPost, LogoutPath); resp.StatusCode != http.StatusOK {
		t.Errorf("POST %s with no session = %d, want 200", LogoutPath, resp.StatusCode)
	}
}

// postForm posts form to target on the broker's mux with cookies.
func (ta *testAuth) postForm(target string, form url.Values, cookies ...*http.Cookie) reply {
	req := httptest.NewRequestWithContext(ta.t.Context(), http.MethodPost, testPublicURL+target,
		strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	for _, c := range cookies {
		req.AddCookie(c)
	}
	rec := httptest.NewRecorder()
	ta.mux.ServeHTTP(rec, req)
	return reply{StatusCode: rec.Code, Header: rec.Header(), Body: rec.Body.String()}
}

// formToken returns the form token of the session sc names, or fails.
func (ta *testAuth) formToken(sc *http.Cookie) string {
	ta.t.Helper()
	s, err := ta.store.Session(ta.t.Context(), storeKey(sc.Value))
	if err != nil || s.FormToken == "" {
		ta.t.Fatalf("the session has no form token: %+v, %v", s, err)
	}
	return s.FormToken
}

// A sign-out post without the session's form token, as another site's
// page could make, ends nothing: the session lives on and its cookie
// stays.
func TestLogoutRefusesAPostWithoutTheFormToken(t *testing.T) {
	ta := newTestAuth(t)
	ta.guard(ta.auth.RequireSignIn)
	sc := ta.signIn()
	token := ta.formToken(sc)
	for name, form := range map[string]url.Values{
		"no token":       {},
		"an empty token": {"token": {""}},
		"another token":  {"token": {newID()}},
		"a longer token": {"token": {token + "x"}},
	} {
		resp := ta.postForm(LogoutPath, form, sc)
		if resp.StatusCode != http.StatusForbidden || strings.Contains(resp.Body, msgSignedOut) {
			t.Errorf("%s: POST %s = %d:\n%s", name, LogoutPath, resp.StatusCode, resp.Body)
		}
		for _, c := range resp.Cookies() {
			if c.Name == sessionCookie {
				t.Errorf("%s: the refusal sets the session cookie: %+v", name, c)
			}
		}
		if resp := ta.get("/board/", sc); resp.StatusCode != http.StatusOK {
			t.Fatalf("%s: GET with the session after a refused sign-out = %d, want 200", name, resp.StatusCode)
		}
	}
	if resp := ta.do(http.MethodPost, LogoutPath+"?token="+url.QueryEscape(token), sc); resp.StatusCode != http.StatusForbidden {
		t.Errorf("POST %s with the token in the address = %d, want 403", LogoutPath, resp.StatusCode)
	}
	if resp := ta.postForm(LogoutPath, url.Values{"token": {token}}, sc); resp.StatusCode != http.StatusOK {
		t.Errorf("POST %s with the token = %d, want 200", LogoutPath, resp.StatusCode)
	}
}

func TestContextWithSession(t *testing.T) {
	if _, ok := SessionFrom(t.Context()); ok {
		t.Fatal("an empty context has a session")
	}
	s, ok := SessionFrom(ContextWithSession(t.Context(), Session{Subject: "person-2"}))
	if !ok || s.Subject != "person-2" {
		t.Errorf("SessionFrom() = %+v, %v; want person-2's session", s, ok)
	}
}
