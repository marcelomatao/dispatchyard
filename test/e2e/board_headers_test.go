//go:build e2e

package e2e

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
)

// boardPolicy is the content security policy every response of the board
// carries.
const boardPolicy = "default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; " +
	"frame-ancestors 'none'; form-action 'self'; base-uri 'none'; " +
	"require-trusted-types-for 'script'; trusted-types board"

// TestE2EBoardHardening checks the board as the built broker serves it,
// over HTTP as a browser would, signed in through Dex as an operator up
// to level D: every route, its errors and redirects, the sign-in routes,
// the static files and the live stream carry the security headers; every
// cookie the broker sets is __Host-, Secure, HttpOnly and SameSite=Lax;
// posts another site's page could make, or without the session's form
// token, change nothing; and reading every page changes nothing either.
func TestE2EBoardHardening(t *testing.T) {
	lc := startLiveCluster(t)
	id := lc.raise(t, "Roll back the canary?")
	b := (&signInCluster{base: lc.base, ca: lc.ca}).browser(t)
	code, board := b.get(t, lc.base+"/board")
	if code != http.StatusOK || !strings.Contains(board, "signed in as kilgore@kilgore.trout") {
		t.Fatalf("the board = %d, want 200 for kilgore@kilgore.trout:\n%s", code, board)
	}
	token := formToken(t, board)
	q := "?customer=acme"
	answerPath := "/board/blockers/" + id + "/answer" + q

	t.Run("headers", func(t *testing.T) {
		for _, c := range []struct {
			method, path string
			form         url.Values
			header       http.Header
			status       int
		}{
			{method: http.MethodGet, path: "/", status: http.StatusSeeOther},
			{method: http.MethodGet, path: "/auth/login", status: http.StatusFound},
			{method: http.MethodGet, path: "/auth/callback", status: http.StatusBadRequest},
			{method: http.MethodPost, path: "/auth/logout", form: url.Values{}, status: http.StatusForbidden},
			{method: http.MethodGet, path: "/static/board.js", status: http.StatusOK},
			{method: http.MethodGet, path: "/static/board.css", status: http.StatusOK},
			{method: http.MethodGet, path: "/static/nothing.js", status: http.StatusNotFound},
			{method: http.MethodGet, path: "/static/", status: http.StatusNotFound},
			{method: http.MethodGet, path: "/board", status: http.StatusOK},
			{method: http.MethodGet, path: "/board/blockers", status: http.StatusSeeOther},
			{method: http.MethodGet, path: "/board/blockers" + q, status: http.StatusOK},
			{method: http.MethodGet, path: "/board/blockers?customer=nobody", status: http.StatusNotFound},
			{method: http.MethodGet, path: "/board/blockers/" + id + q, status: http.StatusOK},
			{method: http.MethodGet, path: "/board/blockers/blk_nope" + q, status: http.StatusNotFound},
			{method: http.MethodGet, path: answerPath, status: http.StatusOK},
			{method: http.MethodPost, path: answerPath, form: url.Values{"option": {"yes"}}, status: http.StatusForbidden},
			{
				method: http.MethodPost, path: answerPath, form: url.Values{"option": {"yes"}, "token": {token}},
				header: http.Header{"Sec-Fetch-Site": {"cross-site"}}, status: http.StatusForbidden,
			},
			{method: http.MethodGet, path: "/board/agents" + q, status: http.StatusOK},
			{method: http.MethodGet, path: "/board/events" + q, status: http.StatusOK},
			{method: http.MethodGet, path: "/board/measures" + q, status: http.StatusOK},
			{method: http.MethodGet, path: "/board/rules" + q, status: http.StatusOK},
			{method: http.MethodGet, path: "/board/notes" + q, status: http.StatusOK},
			{method: http.MethodGet, path: "/board/live" + q + "&view=nothing", status: http.StatusBadRequest},
			{method: http.MethodGet, path: "/board/live" + q + "&view=agents", status: http.StatusOK},
			{method: http.MethodGet, path: "/events/v1", status: http.StatusUnauthorized},
			{method: http.MethodGet, path: "/nothing-here", status: http.StatusNotFound},
			{method: http.MethodDelete, path: "/board/agents" + q, status: http.StatusMethodNotAllowed},
		} {
			name := c.method + " " + c.path
			status, header := b.exchange(t, c.method, c.path, c.form, c.header)
			if status != c.status {
				t.Errorf("%s = %d, want %d", name, status, c.status)
			}
			cache := "no-store"
			if c.status == http.StatusOK && strings.HasPrefix(c.path, "/static/") {
				cache = "no-cache"
			}
			for k, want := range map[string]string{
				"Content-Security-Policy": boardPolicy,
				"X-Content-Type-Options":  "nosniff",
				"Referrer-Policy":         "no-referrer",
				"Cache-Control":           cache,
			} {
				if got := header.Values(k); len(got) != 1 || got[0] != want {
					t.Errorf("%s: %s = %q, want %q", name, k, got, want)
				}
			}
		}
	})

	t.Run("cookies", func(t *testing.T) {
		if len(b.setCookies) == 0 {
			t.Fatal("signing in set no cookie")
		}
		for _, set := range b.setCookies {
			if !strings.HasPrefix(set, "__Host-") || strings.Contains(strings.ToLower(set), "domain=") {
				t.Errorf("the cookie %q is not a __Host- cookie of the broker alone", set)
			}
			for _, attr := range []string{"; Path=/", "; HttpOnly", "; Secure", "; SameSite=Lax"} {
				if !strings.Contains(set, attr) {
					t.Errorf("the cookie %q lacks %s", set, attr)
				}
			}
		}
	})

	t.Run("forged writes", func(t *testing.T) {
		before := newestEvent(t, b)
		good := url.Values{"option": {"yes"}, "reason": {"why not"}, "token": {token}}
		for _, path := range []string{answerPath, "/auth/logout"} {
			for _, c := range []struct {
				name   string
				form   url.Values
				header http.Header
			}{
				{"cross-site", good, http.Header{"Sec-Fetch-Site": {"cross-site"}}},
				{"from another origin", good, http.Header{"Origin": {"https://evil.example"}}},
				{"no token", url.Values{"option": {"yes"}, "reason": {"why not"}}, nil},
				{"another token", url.Values{"option": {"yes"}, "reason": {"why not"}, "token": {"forged"}}, nil},
			} {
				if status, _ := b.exchange(t, http.MethodPost, path, c.form, c.header); status != http.StatusForbidden {
					t.Errorf("POST %s, %s = %d, want 403", path, c.name, status)
				}
			}
		}
		if code, _ := b.getNoFollow(t, "/board"); code != http.StatusOK {
			t.Fatalf("GET /board after the forged posts = %d, want 200: still signed in", code)
		}
		if after := newestEvent(t, b); after != before {
			t.Errorf("forged posts moved the log from event %s to %s", before, after)
		}
	})

	t.Run("reads change nothing", func(t *testing.T) {
		before := newestEvent(t, b)
		for _, path := range []string{
			"/", "/board", "/board/blockers" + q, "/board/blockers" + q + "&state=all",
			"/board/blockers/" + id + q, answerPath + "&option=yes&token=" + url.QueryEscape(token),
			"/board/agents" + q, "/board/events" + q, "/board/measures" + q, "/static/board.js",
		} {
			b.exchange(t, http.MethodGet, path, nil, nil)
		}
		if after := newestEvent(t, b); after != before {
			t.Errorf("reading the board moved the log from event %s to %s", before, after)
		}
		if code, page := b.get(t, lc.base+"/board/blockers/"+id+q); code != http.StatusOK ||
			!strings.Contains(page, `id="answer-link"`) {
			t.Errorf("the blocker = %d, want it still open to answer", code)
		}
	})
}

// exchange sends a request to path on the broker, with form as its body
// when it is not nil, and returns the response's status and headers,
// without following a redirect. A live stream's body is not read.
func (b *browser) exchange(t *testing.T, method, path string, form url.Values, header http.Header,
) (int, http.Header) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req, err := http.NewRequestWithContext(ctx, method, b.base+path, body)
	if err != nil {
		t.Fatal(err)
	}
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	for k, v := range header {
		req.Header[k] = v
	}
	b.noFollow = true
	defer func() { b.noFollow = false }()
	resp, err := b.client.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	b.setCookies = append(b.setCookies, resp.Header.Values("Set-Cookie")...)
	if resp.Header.Get("Content-Type") != "text/event-stream" {
		if _, err := io.Copy(io.Discard, resp.Body); err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
	}
	return resp.StatusCode, resp.Header
}

// newestEventPattern finds the first row of the timeline, the newest.
var newestEventPattern = regexp.MustCompile(`<tr id="event-([0-9]+)">`)

// newestEvent returns the position of the newest event of acme's log, as
// the timeline shows it.
func newestEvent(t *testing.T, b *browser) string {
	t.Helper()
	code, page := b.get(t, b.base+"/board/events?customer=acme")
	m := newestEventPattern.FindStringSubmatch(page)
	if code != http.StatusOK || m == nil {
		t.Fatalf("the timeline = %d, with no event:\n%s", code, page)
	}
	return m[1]
}
