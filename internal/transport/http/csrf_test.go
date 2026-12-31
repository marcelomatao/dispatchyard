package httptransport

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/marcelomatao/dispatchyard/internal/identity/oidc"
)

// postForms returns the token each form of p that posts sends, by the
// form's action.
func postForms(p page) map[string]string {
	out := map[string]string{}
	for _, f := range p.all("form") {
		if attr(f, "method") != "post" {
			continue
		}
		token := ""
		for _, in := range (page{root: f}).all("input") {
			if attr(in, "type") == "hidden" && attr(in, "name") == "token" {
				token = attr(in, "value")
			}
		}
		out[attr(f, "action")] = token
	}
	return out
}

// Every form a page posts, sign-out's included, sends the session's form
// token, so a post the board did not make can be told from one it did.
func TestEveryPostFormSendsTheFormToken(t *testing.T) {
	w := newWorld(t)
	id := w.raiseSimple(t, "C", "Roll back?", 0)
	q := "?customer=local"
	noRole := person("nora@example.test", []string{"staff"}, boardNow)
	for _, c := range []struct {
		who    fakeSignIn
		target string
		status int
		posts  int
	}{
		{aViewerNow, "/board", http.StatusOK, 1},
		{aViewerNow, "/board/blockers" + q, http.StatusOK, 1},
		{aViewerNow, "/board/blockers/" + id + q, http.StatusOK, 1},
		{anOperatorNow, "/board/blockers/" + id + "/answer" + q, http.StatusOK, 2},
		{aViewerNow, "/board/agents" + q, http.StatusOK, 1},
		{aViewerNow, "/board/leases" + q, http.StatusOK, 1},
		{aViewerNow, "/board/events" + q, http.StatusOK, 1},
		{aViewerNow, "/board/measures" + q, http.StatusOK, 1},
		{anAdminNow, "/board/machines/join" + q, http.StatusOK, 2},
		{aViewerNow, "/board/rules" + q, http.StatusOK, 1},
		{anOperatorNow, "/board/rules" + q, http.StatusOK, 2},
		{aViewerNow, "/board/notes" + q, http.StatusOK, 1},
		{aViewerNow, "/board/learned" + q, http.StatusOK, 1},
		{anOperatorNow, "/board/notes" + q, http.StatusOK, 2},
		{aViewerNow, "/board/blockers/blk_nope" + q, http.StatusNotFound, 1},
		{noRole, "/board", http.StatusForbidden, 1},
	} {
		rec := w.get(t, c.who, c.target)
		if rec.Code != c.status {
			t.Errorf("GET %s = %d, want %d", c.target, rec.Code, c.status)
		}
		forms := postForms(parsePage(t, rec.Body.String()))
		if len(forms) != c.posts {
			t.Errorf("GET %s: %d forms post, want %d: %v", c.target, len(forms), c.posts, forms)
		}
		for action, token := range forms {
			if token != c.who.session.FormToken {
				t.Errorf("GET %s: the form to %s sends the token %q, want the session's %q",
					c.target, action, token, c.who.session.FormToken)
			}
		}
	}
}

// Every route that changes something refuses a post another site's page
// makes, whether the browser says so in Sec-Fetch-Site or only in Origin,
// and the answer route refuses a post without the session's form token
// or with another; none of them changes the log. (Sign-out's form token
// is checked by package oidc, which serves it.)
func TestEveryWriteRouteRefusesForgedPosts(t *testing.T) {
	w := newWorld(t)
	id := w.raiseSimple(t, "C", "Roll back?", 0)
	answerRoute := "/board/blockers/" + id + "/answer?customer=local"
	token := anOperatorNow.session.FormToken
	targets := map[string]string{
		"POST " + oidc.LogoutPath:           oidc.LogoutPath,
		"POST /board/blockers/{id}/answer":  answerRoute,
		"POST /board/blockers/{id}/reverse": "/board/blockers/" + id + "/reverse?customer=local",
		"POST /board/machines/join":         "/board/machines/join?customer=local",
		"POST /board/leases/{id}/keep":      "/board/leases/lse_x/keep?customer=local",
		"POST /board/leases/{id}/release":   "/board/leases/lse_x/release?customer=local",
		"POST /board/rules":                 "/board/rules?customer=local",
		"POST /board/rules/{id}/confirm":    "/board/rules/rul_x/confirm?customer=local",
		"POST /board/rules/{id}/rollback":   "/board/rules/rul_x/rollback?customer=local",
		"POST /board/rules/{id}/reject":     "/board/rules/rul_x/reject?customer=local",
		"POST /board/rules/{id}/remove":     "/board/rules/rul_x/remove?customer=local",
		"POST /board/notes":                 "/board/notes?customer=local",
		"POST /board/learned/rollback":      "/board/learned/rollback?customer=local",
	}
	for pattern := range webPermissions() {
		if !strings.HasPrefix(pattern, "GET ") {
			if _, ok := targets[pattern]; !ok {
				t.Errorf("route %q changes something and has no case here", pattern)
			}
		}
	}
	good := url.Values{"token": {token}, "option": {"yes"}, "reason": {"why not"}}
	cases := []struct {
		name   string
		form   url.Values
		header http.Header
	}{
		{"cross-site", good, http.Header{"Sec-Fetch-Site": {"cross-site"}}},
		{"same site, another origin", good, http.Header{"Sec-Fetch-Site": {"same-site"}}},
		{"another origin", good, http.Header{"Origin": {"https://evil.example"}}},
		{"an origin of null", good, http.Header{"Origin": {"null"}}},
	}
	before := w.headCursor(t, "local")
	for pattern, target := range targets {
		for _, c := range cases {
			rec := w.serve(t, anOperatorNow, http.MethodPost, target, c.form, c.header)
			if rec.Code != http.StatusForbidden {
				t.Errorf("%s, %s: POST = %d, want 403", pattern, c.name, rec.Code)
			}
		}
	}
	for name, form := range map[string]url.Values{
		"no token":      {"option": {"yes"}, "reason": {"why not"}},
		"another token": {"token": {"form-token-of-someone"}, "option": {"yes"}, "reason": {"why not"}},
	} {
		if rec := w.serve(t, anOperatorNow, http.MethodPost, answerRoute, form, nil); rec.Code != http.StatusForbidden {
			t.Errorf("an answer with %s = %d, want 403", name, rec.Code)
		}
	}
	if after := w.headCursor(t, "local"); after != before {
		t.Errorf("refused posts moved the log from %s to %s", before, after)
	}
	w.checkUnanswered(t, id)
}

// No GET route changes the log, whoever opens it.
func TestGetRoutesChangeNothing(t *testing.T) {
	w := newWorld(t)
	id := w.raiseSimple(t, "C", "Roll back?", 0)
	answered := w.raiseSimple(t, "B", "Tag it?", 0)
	w.answerAs(t, answered)
	everyone := person("root@example.test", []string{"dy-viewers", "dy-leads", "dy-admins", "dy-auditors"}, boardNow)
	q := "?customer=local"
	targets := map[string][]string{
		"GET " + oidc.LoginPath:            {oidc.LoginPath},
		"GET " + oidc.CallbackPath:         {oidc.CallbackPath},
		"GET /{$}":                         {"/"},
		"GET /static/":                     {"/static/board.js", "/static/board.css"},
		"GET /board":                       {"/board"},
		"GET /board/blockers":              {"/board/blockers" + q, "/board/blockers" + q + "&state=all"},
		"GET /board/blockers/{id}":         {"/board/blockers/" + id + q, "/board/blockers/" + answered + q},
		"GET /board/blockers/{id}/answer":  {"/board/blockers/" + id + "/answer" + q + "&option=yes&token=" + everyone.session.FormToken},
		"GET /board/blockers/{id}/reverse": {"/board/blockers/" + answered + "/reverse" + q + "&option=no&token=" + everyone.session.FormToken},
		"GET /board/agents":                {"/board/agents" + q},
		"GET /board/leases":                {"/board/leases" + q},
		"GET /board/machines":              {"/board/machines" + q},
		"GET /board/machines/join":         {"/board/machines/join" + q},
		"GET /board/measures":              {"/board/measures" + q},
		"GET /board/events":                {"/board/events" + q},
		"GET /board/rules":                 {"/board/rules" + q},
		"GET /board/notes":                 {"/board/notes" + q + "&notes=x&version=0&token=" + everyone.session.FormToken},
		"GET /board/learned":               {"/board/learned" + q + "&loop=sizes&of=test&version=1&token=" + everyone.session.FormToken},
		"GET " + livePath:                  {livePath + q + "&view=blockers"},
		"GET " + EventsPath:                {EventsPath},
	}
	for pattern := range webPermissions() {
		if _, ok := targets[pattern]; strings.HasPrefix(pattern, "GET ") && !ok {
			t.Errorf("route %q has no case here", pattern)
		}
	}
	before := w.headCursor(t, "local")
	for _, list := range targets {
		for _, target := range list {
			w.get(t, everyone, target)
		}
	}
	if after := w.headCursor(t, "local"); after != before {
		t.Errorf("GET requests moved the log from %s to %s", before, after)
	}
	w.checkUnanswered(t, id)
}
