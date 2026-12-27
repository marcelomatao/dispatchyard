package httptransport

import (
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"golang.org/x/net/html"
)

// liveURLOf returns the address a page asks its script to follow, or ""
// for a page that follows nothing.
func liveURLOf(t *testing.T, p page) string {
	t.Helper()
	mains := p.all("main")
	if len(mains) != 1 {
		t.Fatalf("the page has %d <main>", len(mains))
	}
	return attr(mains[0], "data-live-url")
}

// A page whose section the board keeps up to date names the live route
// that sends it, from the log's position as the page read it, so the
// browser misses nothing between the page and the stream.
func TestPagesNameTheirLiveRoute(t *testing.T) {
	w := newWorld(t)
	w.raiseSimple(t, "C", "Roll back?", 0)
	lb := startLive(t, w, aViewerNow, EventsOptions{})
	head := w.headCursor(t, "local")
	for _, c := range []struct {
		page string
		want url.Values
	}{
		{"/board/blockers?customer=local", url.Values{"view": {"blockers"}, "state": {"open"}}},
		{"/board/blockers?customer=local&state=answered&from=0", url.Values{"view": {"blockers"}, "state": {"answered"}}},
		{"/board/agents?customer=local", url.Values{"view": {"agents"}}},
		{"/board/events?customer=local", url.Values{"view": {"events"}}},
	} {
		t.Run(c.page, func(t *testing.T) {
			p := lb.page(t, c.page)
			if s := p.byID("stale"); s == nil || !slices.ContainsFunc(s.Attr, func(a html.Attribute) bool { return a.Key == "hidden" }) {
				t.Error("the page has no hidden #stale for board.js to show while the stream is closed")
			}
			live := liveURLOf(t, p)
			u, err := url.Parse(live)
			if err != nil || u.Path != livePath || u.Host != "" {
				t.Fatalf("data-live-url = %q, want the live route on the broker", live)
			}
			c.want.Set("customer", "local")
			c.want.Set("after", head)
			if got := u.Query(); got.Encode() != c.want.Encode() {
				t.Errorf("the live route's query = %v, want %v", got, c.want)
			}
			st := lb.open(t, live, "")
			if m := st.next(t); st.resp.StatusCode != http.StatusOK || m.id != head {
				t.Errorf("GET %s = %d, first message %+v", live, st.resp.StatusCode, m)
			}
		})
	}
	// An older page of the timeline, and a board without live updates,
	// follow nothing.
	if live := liveURLOf(t, w.okPage(t, aViewerNow, "/board/events?customer=local")); live != "" {
		t.Errorf("a board without live updates names %q", live)
	}
	if live := liveURLOf(t, lb.page(t, "/board/events?customer=local&before=2")); live != "" {
		t.Errorf("an older page of the timeline names %q", live)
	}
}

// page GETs target from lb, checks it is a 200 page with no code of its
// own, and returns it parsed.
func (lb *liveBoard) page(t *testing.T, target string) page {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, lb.srv.URL+target, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := lb.srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("GET %s = %d, %v:\n%s", target, resp.StatusCode, err, body)
	}
	p := parsePage(t, string(body))
	checkNoInlineCode(t, p)
	return p
}

// The board's script never builds HTML from strings or runs any: the only
// HTML it parses is the broker's, in a <template>, which runs nothing.
func TestBoardScriptBuildsNoHTML(t *testing.T) {
	js, err := os.ReadFile("web/static/board.js")
	if err != nil {
		t.Fatal(err)
	}
	src := string(js)
	for _, banned := range []string{"eval(", "Function(", "outerHTML", "insertAdjacentHTML", "document.write",
		"setHTMLUnsafe", "parseHTMLUnsafe", "createContextualFragment", ".src =", ".href ="} {
		if strings.Contains(src, banned) {
			t.Errorf("board.js uses %s", banned)
		}
	}
	sets := regexp.MustCompile(`(\w+)\.innerHTML\s*=`).FindAllStringSubmatch(src, -1)
	if len(sets) != 1 || !regexp.MustCompile(`const `+sets[0][1]+` = document\.createElement\("template"\)`).MatchString(src) {
		t.Errorf("board.js sets innerHTML %v, want once, on a <template> it made", sets)
	}
	if !strings.Contains(src, "new EventSource(") || !strings.Contains(src, `getElementById("stale")`) {
		t.Error("board.js does not follow the live route, or does not say when it cannot")
	}
}
