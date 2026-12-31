//go:build integration

package httptransport

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/marcelomatao/dispatchyard/internal/identity/oidc"
)

// webPersona is a person in the table: not signed in, or signed in with
// groups that the test roles map to roles.
type webPersona struct {
	name     string
	signedIn bool
	groups   []string
}

var webPersonas = []webPersona{
	{name: "no sign-in"},
	{name: "no role", signedIn: true, groups: []string{"staff"}},
	{name: "viewer", signedIn: true, groups: []string{"dy-viewers"}},
	{name: "operator", signedIn: true, groups: []string{"dy-operators"}},
	{name: "admin", signedIn: true, groups: []string{"dy-admins"}},
	{name: "auditor", signedIn: true, groups: []string{"dy-auditors"}},
	{name: "admin and operator", signedIn: true, groups: []string{"dy-admins", "dy-operators"}},
}

// webRoute is one route of the pages with what each persona gets: the
// status for those in allowed, and for the others a redirect to sign in
// when not signed in and 403 when signed in. An API route takes a bearer
// token and never the browser's sign-in, so every persona here gets 401;
// TestIntegrationAPIRoutesAgainstEveryRole tries it with bearer tokens.
type webRoute struct {
	pattern string
	method  string
	path    string
	status  int
	allowed []string
	api     bool
}

// readers are the personas whose roles allow reading the board.
var readers = []string{"viewer", "operator", "admin", "admin and operator"}

var allPersonas = []string{"no sign-in", "no role", "viewer", "operator", "admin", "auditor", "admin and operator"}

// webRoutes is every route of the pages. TestIntegrationEveryWebRouteHasARow
// fails when one is missing.
var webRoutes = []webRoute{
	{pattern: "GET " + oidc.LoginPath, method: http.MethodGet, path: oidc.LoginPath, status: http.StatusOK, allowed: allPersonas},
	{pattern: "GET " + oidc.CallbackPath, method: http.MethodGet, path: oidc.CallbackPath, status: http.StatusOK, allowed: allPersonas},
	{pattern: "POST " + oidc.LogoutPath, method: http.MethodPost, path: oidc.LogoutPath, status: http.StatusOK, allowed: allPersonas},
	{pattern: "GET /{$}", method: http.MethodGet, path: "/", status: http.StatusSeeOther, allowed: allPersonas},
	{pattern: "GET /static/", method: http.MethodGet, path: "/static/board.css", status: http.StatusOK, allowed: allPersonas},
	{
		pattern: "GET /board", method: http.MethodGet, path: "/board", status: http.StatusOK,
		allowed: readers,
	},
	// With no customer named, the list sends readers to the first page.
	{
		pattern: "GET /board/blockers", method: http.MethodGet, path: "/board/blockers", status: http.StatusSeeOther,
		allowed: readers,
	},
	{
		pattern: "GET /board/blockers/{id}", method: http.MethodGet, path: "/board/blockers/blk_1",
		status: http.StatusSeeOther, allowed: readers,
	},
	{
		pattern: "GET /board/blockers/{id}/answer", method: http.MethodGet, path: "/board/blockers/blk_1/answer",
		status: http.StatusSeeOther, allowed: []string{"operator"},
	},
	{
		pattern: "GET /board/blockers/{id}/reverse", method: http.MethodGet, path: "/board/blockers/blk_1/reverse",
		status: http.StatusSeeOther, allowed: []string{"operator"},
	},
	{
		pattern: "GET /board/agents", method: http.MethodGet, path: "/board/agents", status: http.StatusSeeOther,
		allowed: readers,
	},
	{
		pattern: "GET /board/leases", method: http.MethodGet, path: "/board/leases", status: http.StatusSeeOther,
		allowed: readers,
	},
	{
		pattern: "GET /board/machines", method: http.MethodGet, path: "/board/machines", status: http.StatusSeeOther,
		allowed: readers,
	},
	{
		pattern: "GET /board/measures", method: http.MethodGet, path: "/board/measures", status: http.StatusSeeOther,
		allowed: readers,
	},
	{
		pattern: "GET /board/events", method: http.MethodGet, path: "/board/events", status: http.StatusSeeOther,
		allowed: readers,
	},
	{
		pattern: "GET /board/rules", method: http.MethodGet, path: "/board/rules", status: http.StatusSeeOther,
		allowed: readers,
	},
	{
		pattern: "GET /board/notes", method: http.MethodGet, path: "/board/notes", status: http.StatusSeeOther,
		allowed: readers,
	},
	{
		pattern: "GET /board/learned", method: http.MethodGet, path: "/board/learned", status: http.StatusSeeOther,
		allowed: readers,
	},
	// The posts carry no form token, so even an operator is refused.
	{
		pattern: "POST /board/rules", method: http.MethodPost, path: "/board/rules", status: http.StatusForbidden,
		allowed: readers,
	},
	{
		pattern: "POST /board/rules/{id}/confirm", method: http.MethodPost, path: "/board/rules/rul_1/confirm",
		status: http.StatusForbidden, allowed: []string{"operator"},
	},
	{
		pattern: "POST /board/rules/{id}/rollback", method: http.MethodPost, path: "/board/rules/rul_1/rollback",
		status: http.StatusForbidden, allowed: []string{"operator"},
	},
	{
		pattern: "POST /board/rules/{id}/reject", method: http.MethodPost, path: "/board/rules/rul_1/reject",
		status: http.StatusForbidden, allowed: readers,
	},
	{
		pattern: "POST /board/rules/{id}/remove", method: http.MethodPost, path: "/board/rules/rul_1/remove",
		status: http.StatusForbidden, allowed: readers,
	},
	{
		pattern: "POST /board/learned/rollback", method: http.MethodPost, path: "/board/learned/rollback", status: http.StatusForbidden,
		allowed: []string{"admin"},
	},
	{
		pattern: "POST /board/notes", method: http.MethodPost, path: "/board/notes", status: http.StatusForbidden,
		allowed: []string{"operator"},
	},
	// A page route, not an API one; with no stream to run on, readers are
	// told it is not available.
	{
		pattern: "GET " + livePath, method: http.MethodGet, path: livePath, status: http.StatusServiceUnavailable,
		allowed: readers,
	},
	// The post carries no form token, so even an operator is refused.
	{
		pattern: "POST /board/blockers/{id}/answer", method: http.MethodPost, path: "/board/blockers/blk_1/answer",
		status: http.StatusForbidden, allowed: []string{"operator"},
	},
	{
		pattern: "POST /board/blockers/{id}/reverse", method: http.MethodPost, path: "/board/blockers/blk_1/reverse",
		status: http.StatusForbidden, allowed: []string{"operator"},
	},
	// An owner's answer about a lease: operators, and the post carries no
	// form token, so even an operator is refused.
	{
		pattern: "POST /board/leases/{id}/keep", method: http.MethodPost, path: "/board/leases/lse_1/keep",
		status: http.StatusForbidden, allowed: []string{"operator"},
	},
	{
		pattern: "POST /board/leases/{id}/release", method: http.MethodPost, path: "/board/leases/lse_1/release",
		status: http.StatusForbidden, allowed: []string{"operator"},
	},
	// The board here serves no machines, so an admin is told so; the post
	// carries no form token, so even an admin is refused.
	{
		pattern: "GET /board/machines/join", method: http.MethodGet, path: "/board/machines/join",
		status: http.StatusServiceUnavailable, allowed: []string{"admin", "admin and operator"},
	},
	{
		pattern: "POST /board/machines/join", method: http.MethodPost, path: "/board/machines/join",
		status: http.StatusForbidden, allowed: []string{"admin", "admin and operator"},
	},
	{pattern: "GET " + EventsPath, method: http.MethodGet, path: EventsPath, status: http.StatusOK, api: true},
}

// TestIntegrationEveryWebRouteAgainstEveryRole opens every page over HTTP
// as every persona.
func TestIntegrationEveryWebRouteAgainstEveryRole(t *testing.T) {
	roles := testRoles(t)
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	for _, p := range webPersonas {
		s := fakeSignIn{signedIn: p.signedIn, session: oidc.Session{Subject: "person-1", Groups: p.groups}}
		srv := httptest.NewServer(NewWebHandler(s, roles, Board{}, WithEvents(Caller{Auth: headerAuth{}}, whoCalls)))
		for _, r := range webRoutes {
			t.Run(r.pattern+" as "+p.name, func(t *testing.T) {
				want := r.status
				switch {
				case r.api:
					want = http.StatusUnauthorized
				case slices.Contains(r.allowed, p.name):
				case !p.signedIn:
					want = http.StatusSeeOther
				default:
					want = http.StatusForbidden
				}
				req, err := http.NewRequestWithContext(t.Context(), r.method, srv.URL+r.path, nil)
				if err != nil {
					t.Fatal(err)
				}
				resp, err := client.Do(req)
				if err != nil {
					t.Fatal(err)
				}
				_ = resp.Body.Close()
				if resp.StatusCode != want {
					t.Errorf("%s %s = %d, want %d", r.method, r.path, resp.StatusCode, want)
				}
				if want == http.StatusSeeOther && !slices.Contains(r.allowed, p.name) &&
					resp.Header.Get("Location") != oidc.LoginURL(r.path, 0) {
					t.Errorf("redirect to %q, want to sign in", resp.Header.Get("Location"))
				}
			})
		}
		srv.Close()
	}
}

// TestIntegrationEveryWebRouteHasARow fails when a route of the pages has
// no row in webRoutes.
func TestIntegrationEveryWebRouteHasARow(t *testing.T) {
	for pattern := range webPermissions() {
		if !slices.ContainsFunc(webRoutes, func(r webRoute) bool { return r.pattern == pattern }) {
			t.Errorf("route %q has no row in webRoutes", pattern)
		}
	}
}

// TestIntegrationAPIRoutesAgainstEveryRole calls every API route of the
// pages' listener over HTTP with a bearer for every role, and none.
func TestIntegrationAPIRoutesAgainstEveryRole(t *testing.T) {
	srv := httptest.NewServer(NewWebHandler(fakeSignIn{}, testRoles(t), Board{}, WithEvents(Caller{Auth: headerAuth{}}, whoCalls)))
	t.Cleanup(srv.Close)
	allowed := map[string]int{"": http.StatusUnauthorized, "Test nobody": http.StatusForbidden,
		"Test viewer": http.StatusOK, "Test operator": http.StatusOK, "Test admin": http.StatusOK,
		"Test auditor": http.StatusOK}
	for _, r := range webRoutes {
		if !r.api {
			continue
		}
		for authorization, want := range allowed {
			req, err := http.NewRequestWithContext(t.Context(), r.method, srv.URL+r.path, nil)
			if err != nil {
				t.Fatal(err)
			}
			if authorization != "" {
				req.Header.Set("Authorization", authorization)
			}
			resp, err := srv.Client().Do(req)
			if err != nil {
				t.Fatal(err)
			}
			_ = resp.Body.Close()
			if resp.StatusCode != want {
				t.Errorf("%s as %q = %d, want %d", r.pattern, authorization, resp.StatusCode, want)
			}
		}
	}
}
