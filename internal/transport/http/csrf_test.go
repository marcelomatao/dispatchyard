package httptransport

import (
	"net/http"
	"testing"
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
		{aViewerNow, "/board/events" + q, http.StatusOK, 1},
		{aViewerNow, "/board/measures" + q, http.StatusOK, 1},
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
