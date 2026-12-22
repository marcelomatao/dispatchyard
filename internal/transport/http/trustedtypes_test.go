package httptransport

import (
	"net/http"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// The policy requires Trusted Types and allows one policy, the board's:
// any script that puts a string into a sink that parses HTML or loads
// code, but through that policy, is refused by the browser.
func TestBoardRequiresTrustedTypes(t *testing.T) {
	rec := serveWeb(t, aViewer, http.MethodGet, "/board", nil)
	directives := strings.Split(rec.Header().Get("Content-Security-Policy"), "; ")
	for _, want := range []string{"require-trusted-types-for 'script'", "trusted-types board"} {
		if !slices.Contains(directives, want) {
			t.Errorf("the policy %q has no %q", directives, want)
		}
	}
}

// The board's script makes the one policy the page allows, and passes
// through it the only HTML it parses, the broker's sections, into the one
// sink it uses.
func TestBoardScriptMakesOneTrustedTypesPolicy(t *testing.T) {
	js, err := os.ReadFile("web/static/board.js")
	if err != nil {
		t.Fatal(err)
	}
	src := string(js)
	if n := strings.Count(src, "createPolicy("); n != 1 ||
		!strings.Contains(src, `trustedTypes.createPolicy("board", {`) {
		t.Errorf("board.js makes %d policies, want one, called board", n)
	}
	sets := regexp.MustCompile(`\.innerHTML\s*=\s*(.*);`).FindAllStringSubmatch(src, -1)
	if len(sets) != 1 || sets[0][1] != "policy.createHTML(html)" {
		t.Errorf("board.js sets innerHTML to %v, want once, through the policy", sets)
	}
}
