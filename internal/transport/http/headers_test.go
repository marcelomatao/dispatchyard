package httptransport

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/marcelomatao/dispatchyard/internal/identity/oidc"
)

// headerCase is one request to the web handler whose response the
// security headers check.
type headerCase struct {
	name   string
	who    fakeSignIn
	method string
	target string
	form   url.Values
	header http.Header
	status int
	// static marks a static file, which may be cached if revalidated.
	static bool
}

// checkSecurityHeaders fails the test unless h, the headers of the
// response name, are the web handler's: the pages' policy, no sniffing, no referrer, and never
// cached but for a static file, which is revalidated.
func checkSecurityHeaders(t *testing.T, name string, h http.Header, static bool) {
	t.Helper()
	cache := "no-store"
	if static {
		cache = "no-cache"
	}
	for k, want := range map[string]string{
		"Content-Security-Policy": pagePolicy,
		"X-Content-Type-Options":  "nosniff",
		"Referrer-Policy":         "no-referrer",
		"Cache-Control":           cache,
	} {
		if got := h.Values(k); len(got) != 1 || got[0] != want {
			t.Errorf("%s: %s = %q, want %q", name, k, got, want)
		}
	}
	if !strings.Contains(h.Get("Content-Security-Policy"), "frame-ancestors 'none'") {
		t.Errorf("%s: the policy lets other sites frame the page", name)
	}
}

// Every response of the web handler carries the security headers: each
// page, its errors and redirects, a 404, a refused method, a refused
// cross-site post, the sign-in routes, the static files and the event
// stream's refusal.
func TestEveryWebResponseCarriesTheSecurityHeaders(t *testing.T) {
	w := newWorld(t)
	id := w.raiseSimple(t, "C", "Roll back?", 0)
	q := "?customer=local"
	noRole := person("nora@example.test", []string{"staff"}, boardNow)
	cases := []headerCase{
		{name: "the root", method: http.MethodGet, target: "/", status: http.StatusSeeOther},
		{name: "sign-in", method: http.MethodGet, target: oidc.LoginPath, status: http.StatusOK},
		{name: "sign-in's callback", method: http.MethodGet, target: oidc.CallbackPath, status: http.StatusOK},
		{name: "sign-out", method: http.MethodPost, target: oidc.LogoutPath, status: http.StatusOK},
		{name: "a style sheet", method: http.MethodGet, target: "/static/board.css", status: http.StatusOK, static: true},
		{name: "a script", method: http.MethodGet, target: "/static/board.js", status: http.StatusOK, static: true},
		{name: "a static folder", method: http.MethodGet, target: "/static/", status: http.StatusNotFound},
		{name: "a missing static file", method: http.MethodGet, target: "/static/nothing.js", status: http.StatusNotFound},
		{name: "the board signed out", method: http.MethodGet, target: "/board", status: http.StatusSeeOther},
		{name: "the board", who: aViewerNow, method: http.MethodGet, target: "/board", status: http.StatusOK},
		{name: "the board, no role", who: noRole, method: http.MethodGet, target: "/board", status: http.StatusForbidden},
		{name: "blockers", who: aViewerNow, method: http.MethodGet, target: "/board/blockers" + q, status: http.StatusOK},
		{name: "blockers, no customer", who: aViewerNow, method: http.MethodGet, target: "/board/blockers", status: http.StatusSeeOther},
		{name: "blockers, unknown customer", who: aViewerNow, method: http.MethodGet, target: "/board/blockers?customer=nobody", status: http.StatusNotFound},
		{name: "a blocker", who: aViewerNow, method: http.MethodGet, target: "/board/blockers/" + id + q, status: http.StatusOK},
		{name: "an unknown blocker", who: aViewerNow, method: http.MethodGet, target: "/board/blockers/blk_nope" + q, status: http.StatusNotFound},
		{name: "the answer form", who: anOperatorNow, method: http.MethodGet, target: "/board/blockers/" + id + "/answer" + q, status: http.StatusOK},
		{name: "the answer form, to a viewer", who: aViewerNow, method: http.MethodGet, target: "/board/blockers/" + id + "/answer" + q, status: http.StatusForbidden},
		{
			name: "an answer without a token", who: anOperatorNow, method: http.MethodPost,
			target: "/board/blockers/" + id + "/answer" + q, form: url.Values{"option": {"yes"}}, status: http.StatusForbidden,
		},
		{
			name: "an answer from another site", who: anOperatorNow, method: http.MethodPost,
			target: "/board/blockers/" + id + "/answer" + q, header: http.Header{"Sec-Fetch-Site": {"cross-site"}},
			form: url.Values{"option": {"yes"}, "token": {anOperatorNow.session.FormToken}}, status: http.StatusForbidden,
		},
		{name: "agents", who: aViewerNow, method: http.MethodGet, target: "/board/agents" + q, status: http.StatusOK},
		{name: "machines", who: aViewerNow, method: http.MethodGet, target: "/board/machines" + q, status: http.StatusOK},
		{name: "events", who: aViewerNow, method: http.MethodGet, target: "/board/events" + q, status: http.StatusOK},
		{name: "measures", who: aViewerNow, method: http.MethodGet, target: "/board/measures" + q, status: http.StatusOK},
		{name: "rules", who: aViewerNow, method: http.MethodGet, target: "/board/rules" + q, status: http.StatusOK},
		{name: "learned", who: aViewerNow, method: http.MethodGet, target: "/board/learned" + q, status: http.StatusOK},
		{name: "notes", who: aViewerNow, method: http.MethodGet, target: "/board/notes" + q, status: http.StatusOK},
		{name: "the live route, not live", who: aViewerNow, method: http.MethodGet, target: livePath + q + "&view=agents", status: http.StatusServiceUnavailable},
		{name: "the event stream, no token", method: http.MethodGet, target: EventsPath, status: http.StatusUnauthorized},
		{name: "a page that is not there", who: aViewerNow, method: http.MethodGet, target: "/nothing-here", status: http.StatusNotFound},
		{name: "a method a page does not take", who: aViewerNow, method: http.MethodDelete, target: "/board/agents" + q, status: http.StatusMethodNotAllowed},
	}
	for _, c := range cases {
		rec := w.serve(t, c.who, c.method, c.target, c.form, c.header)
		if rec.Code != c.status {
			t.Errorf("%s: %s %s = %d, want %d", c.name, c.method, c.target, rec.Code, c.status)
		}
		checkSecurityHeaders(t, c.name, rec.Header(), c.static)
	}
}

// The live route's stream, and its refusal of a bad request, carry the
// security headers too.
func TestLiveRouteCarriesTheSecurityHeaders(t *testing.T) {
	w := newWorld(t)
	lb := startLive(t, w, aViewerNow, EventsOptions{})
	st := lb.open(t, livePath+"?customer=local&view=agents", "")
	st.next(t)
	checkSecurityHeaders(t, "the live route", st.resp.Header, false)
	bad := lb.open(t, livePath+"?customer=local&view=nothing", "")
	if bad.resp.StatusCode != http.StatusBadRequest {
		t.Errorf("a bad live request = %d, want 400", bad.resp.StatusCode)
	}
	checkSecurityHeaders(t, "a bad live request", bad.resp.Header, false)
}
