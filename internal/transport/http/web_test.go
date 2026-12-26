package httptransport

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/marcelomatao/dispatchyard/internal/identity/oidc"
	"github.com/marcelomatao/dispatchyard/internal/identity/role"
)

// fakeSignIn signs everyone in as session, or no one when signedIn is false.
// It registers the routes oidc.Auth does, plus extra.
type fakeSignIn struct {
	signedIn bool
	session  oidc.Session
	extra    []string
}

func (f fakeSignIn) Register(mux oidc.Router) {
	page := func(body string) func(http.ResponseWriter, *http.Request) {
		return func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(body)) }
	}
	mux.HandleFunc("GET "+oidc.LoginPath, page("to the provider"))
	mux.HandleFunc("GET "+oidc.CallbackPath, page("back from the provider"))
	mux.HandleFunc("POST "+oidc.LogoutPath, page("signed out"))
	for _, pattern := range f.extra {
		mux.HandleFunc(pattern, page("extra"))
	}
}

func (f fakeSignIn) RequireSignIn(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !f.signedIn {
			http.Redirect(w, r, oidc.LoginURL(r.URL.RequestURI(), 0), http.StatusSeeOther)
			return
		}
		next.ServeHTTP(w, r.WithContext(oidc.ContextWithSession(r.Context(), f.session)))
	})
}

func serveWeb(t *testing.T, s SignIn, method, target string, header http.Header) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), method, "https://dy.example.test"+target, nil)
	for k, v := range header {
		req.Header[k] = v
	}
	rec := httptest.NewRecorder()
	NewWebHandler(s, testRoles(t), Board{}).ServeHTTP(rec, req)
	return rec
}

func TestBoardShowsWhoIsSignedIn(t *testing.T) {
	tests := []struct {
		name    string
		session oidc.Session
		want    string
	}{
		{
			name:    "a verified email",
			session: oidc.Session{Subject: "person-1", Email: "ada@example.test", EmailVerified: true, Groups: viewers},
			want:    "signed in as ada@example.test",
		},
		{
			name:    "an email not verified shows the subject",
			session: oidc.Session{Subject: "person-1", Email: "ada@example.test", Groups: viewers},
			want:    "signed in as person-1",
		},
		{
			name:    "the name is escaped",
			session: oidc.Session{Subject: `<script>alert("x")</script>`, Groups: viewers},
			want:    "signed in as &lt;script&gt;alert(&#34;x&#34;)&lt;/script&gt;",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			rec := serveWeb(t, fakeSignIn{signedIn: true, session: tc.session}, http.MethodGet, "/board", nil)
			if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), tc.want) {
				t.Fatalf("GET /board = %d, want 200 with %q:\n%s", rec.Code, tc.want, rec.Body)
			}
			if strings.Contains(rec.Body.String(), "<script>") {
				t.Errorf("the page holds the subject unescaped:\n%s", rec.Body)
			}
			if !strings.Contains(rec.Body.String(), `action="/auth/logout"`) {
				t.Errorf("the page has no sign-out form:\n%s", rec.Body)
			}
			for k, want := range map[string]string{
				"Content-Type":           "text/html; charset=utf-8",
				"Cache-Control":          "no-store",
				"X-Content-Type-Options": "nosniff",
				"Content-Security-Policy": "default-src 'none'; script-src 'self'; style-src 'self'; " +
					"connect-src 'self'; frame-ancestors 'none'; form-action 'self'; base-uri 'none'; " +
					"require-trusted-types-for 'script'; trusted-types board",
			} {
				if got := rec.Header().Get(k); got != want {
					t.Errorf("%s = %q, want %q", k, got, want)
				}
			}
		})
	}
}

func TestBoardSendsStrangersToSignIn(t *testing.T) {
	rec := serveWeb(t, fakeSignIn{}, http.MethodGet, "/board", nil)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != oidc.LoginURL("/board", 0) {
		t.Errorf("GET /board signed out = %d to %q, want 303 to sign in",
			rec.Code, rec.Header().Get("Location"))
	}
}

func TestWebRootGoesToTheBoard(t *testing.T) {
	rec := serveWeb(t, fakeSignIn{}, http.MethodGet, "/", nil)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/board" {
		t.Errorf("GET / = %d to %q, want 303 to /board", rec.Code, rec.Header().Get("Location"))
	}
	if rec := serveWeb(t, fakeSignIn{}, http.MethodGet, "/nothing-here", nil); rec.Code != http.StatusNotFound {
		t.Errorf("GET /nothing-here = %d, want 404", rec.Code)
	}
}

// TestWebRefusesCrossSiteWrites checks that another site cannot make a
// signed-in browser post to the broker, sign-out included.
func TestWebRefusesCrossSiteWrites(t *testing.T) {
	cross := http.Header{"Sec-Fetch-Site": {"cross-site"}}
	if rec := serveWeb(t, fakeSignIn{}, http.MethodPost, oidc.LogoutPath, cross); rec.Code != http.StatusForbidden {
		t.Errorf("cross-site POST %s = %d, want 403", oidc.LogoutPath, rec.Code)
	}
	same := http.Header{"Sec-Fetch-Site": {"same-origin"}}
	if rec := serveWeb(t, fakeSignIn{}, http.MethodPost, oidc.LogoutPath, same); rec.Code != http.StatusOK {
		t.Errorf("same-origin POST %s = %d, want 200", oidc.LogoutPath, rec.Code)
	}
}

// viewers are the groups of a person the test roles make a viewer.
var viewers = []string{"dy-viewers"}

// testRoles maps a group to each role, and operators up to C and up to D.
func testRoles(t *testing.T) role.Mapping {
	t.Helper()
	m, err := role.NewMapping([]role.Grant{
		{Group: "dy-viewers", Roles: []role.Role{role.Viewer}},
		{Group: "dy-level-a", Roles: []role.Role{role.Operator}, MaxLevel: role.LevelA},
		{Group: "dy-operators", Roles: []role.Role{role.Operator}, MaxLevel: role.LevelC},
		{Group: "dy-leads", Roles: []role.Role{role.Operator}, MaxLevel: role.LevelD},
		{Group: "dy-admins", Roles: []role.Role{role.Admin}},
		{Group: "dy-auditors", Roles: []role.Role{role.Auditor}},
	})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// A signed-in person whose groups give no role that opens the board is
// refused, told who they are signed in as, and offered a way out.
func TestBoardRefusesAPersonWithoutTheRole(t *testing.T) {
	for _, groups := range [][]string{nil, {"staff"}, {"dy-auditors"}} {
		s := fakeSignIn{signedIn: true, session: oidc.Session{
			Subject: "person-1", Email: "ada@example.test", EmailVerified: true, Groups: groups,
		}}
		rec := serveWeb(t, s, http.MethodGet, "/board", nil)
		body := rec.Body.String()
		if rec.Code != http.StatusForbidden || !strings.Contains(body, "signed in as ada@example.test") ||
			!strings.Contains(body, "no role") {
			t.Errorf("groups %v: GET /board = %d, want 403 naming the person and the missing role:\n%s",
				groups, rec.Code, body)
		}
		if !strings.Contains(body, `action="/auth/logout"`) {
			t.Errorf("groups %v: the refusal has no sign-out form:\n%s", groups, body)
		}
		if got := rec.Header().Get("Cache-Control"); got != "no-store" {
			t.Errorf("groups %v: Cache-Control = %q, want no-store", groups, got)
		}
	}
}

// TestEveryWebRouteHasAPermission fails when a route the pages register,
// sign-in's included, has no entry in the permissions table, or the table
// names a route nothing registers, so a new page cannot be added without
// deciding who may open it.
func TestEveryWebRouteHasAPermission(t *testing.T) {
	_, registered := newWebMux(fakeSignIn{}, role.Mapping{}, Board{})
	perms := webPermissions()
	for _, pattern := range registered {
		if _, ok := perms[pattern]; !ok {
			t.Errorf("route %q has no permission: add it to webPermissions", pattern)
		}
	}
	for pattern := range perms {
		if !slices.Contains(registered, pattern) {
			t.Errorf("webPermissions names %q, which nothing registers", pattern)
		}
	}
}

// A route registered with no entry in the table is refused to everyone,
// whatever their roles.
func TestWebRouteWithoutAPermissionIsRefused(t *testing.T) {
	everyone := []string{"dy-viewers", "dy-operators", "dy-admins", "dy-auditors"}
	for _, signedIn := range []bool{false, true} {
		s := fakeSignIn{signedIn: signedIn, session: oidc.Session{Subject: "p", Groups: everyone},
			extra: []string{"GET /new-page"}}
		if rec := serveWeb(t, s, http.MethodGet, "/new-page", nil); rec.Code != http.StatusForbidden {
			t.Errorf("signed in %v: GET /new-page = %d, want 403", signedIn, rec.Code)
		}
	}
}
