package httptransport

import (
	"net/http"
	"strings"
	"testing"

	"github.com/marcelomatao/dispatchyard/internal/identity/oidc"
)

// aViewer is signed in as a viewer.
var aViewer = fakeSignIn{signedIn: true, session: oidc.Session{
	Subject: "person-1", Email: "vic@example.test", EmailVerified: true, Groups: viewers,
}}

// Every page of the board is under the strict policy and carries no code
// or style of its own: only the broker's own script and style sheet.
func TestBoardPagesAreUnderAStrictPolicy(t *testing.T) {
	rec := serveWeb(t, aViewer, http.MethodGet, "/board", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /board = %d:\n%s", rec.Code, rec.Body)
	}
	want := "default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; " +
		"frame-ancestors 'none'; form-action 'self'; base-uri 'none'; " +
		"require-trusted-types-for 'script'; trusted-types board"
	if got := rec.Header().Get("Content-Security-Policy"); got != want {
		t.Errorf("Content-Security-Policy = %q, want %q", got, want)
	}
	if got := rec.Header().Get("Referrer-Policy"); got != "no-referrer" {
		t.Errorf("Referrer-Policy = %q, want no-referrer", got)
	}
	p := parsePage(t, rec.Body.String())
	checkNoInlineCode(t, p)
	var scripts, sheets []string
	for _, s := range p.all("script") {
		scripts = append(scripts, attr(s, "src"))
	}
	for _, l := range p.all("link") {
		if attr(l, "rel") == "stylesheet" {
			sheets = append(sheets, attr(l, "href"))
		}
	}
	if strings.Join(scripts, " ") != "/static/board.js" || strings.Join(sheets, " ") != "/static/board.css" {
		t.Errorf("scripts %v and style sheets %v, want the broker's own one of each", scripts, sheets)
	}
}

// The board's first page asks which customer to open, with a form that
// opens that customer's blockers.
func TestBoardHomeAsksForACustomer(t *testing.T) {
	p := parsePage(t, serveWeb(t, aViewer, http.MethodGet, "/board", nil).Body.String())
	forms := p.all("form")
	var found bool
	for _, f := range forms {
		if attr(f, "method") == "get" && attr(f, "action") == "/board/blockers" {
			for _, in := range elements(f, "input") {
				found = found || attr(in, "name") == "customer"
			}
		}
	}
	if !found {
		t.Errorf("the first page has no form that opens a customer's blockers:\n%s", p.text())
	}
	if !strings.Contains(p.text(), "signed in as vic@example.test") {
		t.Errorf("the page does not say who is signed in: %s", p.text())
	}
}

// The style sheet and script are served to anyone, with their types, and
// nothing else under /static/ is.
func TestBoardServesItsStaticFiles(t *testing.T) {
	for path, typ := range map[string]string{
		"/static/board.css": "text/css; charset=utf-8",
		"/static/board.js":  "text/javascript; charset=utf-8",
	} {
		rec := serveWeb(t, fakeSignIn{}, http.MethodGet, path, nil)
		if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != typ ||
			rec.Header().Get("X-Content-Type-Options") != "nosniff" || rec.Body.Len() == 0 {
			t.Errorf("GET %s = %d, %q, %q", path, rec.Code, rec.Header().Get("Content-Type"),
				rec.Header().Get("X-Content-Type-Options"))
		}
	}
	for _, path := range []string{"/static/", "/static/nothing.js", "/static/../web.go", "/static/templates/layout.html"} {
		if rec := serveWeb(t, fakeSignIn{}, http.MethodGet, path, nil); rec.Code == http.StatusOK {
			t.Errorf("GET %s = 200, want it refused", path)
		}
	}
}
