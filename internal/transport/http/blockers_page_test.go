package httptransport

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/blocker"
)

// aViewerNow is a viewer signed in at the board tests' start.
var aViewerNow = person("vic@example.test", viewers, boardNow)

// rowIDs returns the blocker ids of the rows of the blockers table, in
// order.
func rowIDs(p page) []string {
	var out []string
	for _, tr := range p.all("tr") {
		if id, ok := strings.CutPrefix(attr(tr, "id"), "blocker-"); ok {
			out = append(out, id)
		}
	}
	return out
}

// The open blockers come highest level first, and within a level the
// soonest deadline first, those with none last; answered ones are left out.
func TestBlockersPageSortsByLevelThenDeadline(t *testing.T) {
	w := newWorld(t)
	b := w.raiseSimple(t, "B", "Rerun the flaky test?", 0)
	b2 := w.raiseSimple(t, "B", "Rerun the lint?", 5*time.Minute)
	c := w.raiseSimple(t, "C", "Roll back?", 30*time.Minute)
	d1 := w.raiseSimple(t, "D", "Ship it?", time.Hour)
	d2 := w.raiseSimple(t, "D", "Tag it?", 10*time.Minute)
	answered := w.raiseSimple(t, "C", "Open the gate?", 0)
	w.answerAs(t, answered)
	w.raise(t, "acme", blocker.Input{Question: "Another customer's?", Options: []string{"yes", "no"}, Level: "D"})

	p := w.okPage(t, aViewerNow, "/board/blockers?customer=local")
	if got, want := rowIDs(p), []string{d2, d1, c, b2, b}; !slices.Equal(got, want) {
		t.Errorf("rows = %v, want %v", got, want)
	}
	text := p.text()
	for _, s := range []string{"Tag it?", "Ship it?", "Roll back?", "build-bot", "customer local"} {
		if !strings.Contains(text, s) {
			t.Errorf("the page does not show %q:\n%s", s, text)
		}
	}
	if strings.Contains(text, "Another customer's?") || strings.Contains(text, "Open the gate?") {
		t.Errorf("the page shows another customer's or an answered blocker:\n%s", text)
	}
	// Each row links to its blocker, on the same customer.
	var links []string
	for _, a := range p.all("a") {
		if strings.HasPrefix(attr(a, "href"), "/board/blockers/") {
			links = append(links, attr(a, "href"))
		}
	}
	if len(links) != 5 || links[0] != "/board/blockers/"+d2+"?customer=local" {
		t.Errorf("links = %v, want one per row to the blocker", links)
	}
}

func TestBlockersPageFiltersByState(t *testing.T) {
	w := newWorld(t)
	open := w.raiseSimple(t, "C", "Roll back?", 0)
	answered := w.raiseSimple(t, "C", "Open the gate?", 0)
	late := w.raiseSimple(t, "D", "Ship it?", 10*time.Minute)
	w.answerAs(t, answered)
	w.clock.Advance(10 * time.Minute)

	for state, want := range map[string][]string{
		"":              {open},
		"open":          {open},
		"answered":      {answered},
		"past-deadline": {late},
		"all":           {late, open, answered},
	} {
		p := w.okPage(t, aViewerNow, "/board/blockers?customer=local&state="+state)
		if got := rowIDs(p); !slices.Equal(got, want) {
			t.Errorf("state %q: rows = %v, want %v", state, got, want)
		}
	}
	if rec := w.get(t, aViewerNow, "/board/blockers?customer=local&state=maybe"); rec.Code != http.StatusBadRequest {
		t.Errorf("an unknown state = %d, want 400", rec.Code)
	}
}

// A question is shown as text, whatever it holds.
func TestBlockersPageEscapesTheQuestion(t *testing.T) {
	w := newWorld(t)
	hostile := `<script>alert("x")</script><img src=x onerror=alert(1)>`
	w.raise(t, "local", blocker.Input{Question: hostile, Options: []string{"yes", "no"}, Level: "D"})
	rec := w.get(t, aViewerNow, "/board/blockers?customer=local")
	p := parsePage(t, rec.Body.String())
	checkNoInlineCode(t, p)
	if len(p.all("img")) != 0 || len(p.all("script")) != 1 || !strings.Contains(p.text(), hostile) {
		t.Errorf("the question is not shown as text:\n%s", rec.Body)
	}
}

// A long list comes in pages of fifty, with a link to the next page and
// back.
func TestBlockersPagePages(t *testing.T) {
	w := newWorld(t)
	s := w.register(t, "local", "build-bot", "")
	var ids []string
	for i := range blockersPerPage + 1 {
		ids = append(ids, w.raise(t, "local", blocker.Input{
			SessionID: s, Question: fmt.Sprintf("Question %d?", i), Options: []string{"yes", "no"}, Level: "C",
		}))
	}
	p := w.okPage(t, aViewerNow, "/board/blockers?customer=local")
	if got := rowIDs(p); !slices.Equal(got, ids[:blockersPerPage]) {
		t.Fatalf("first page = %d rows, want the first %d", len(got), blockersPerPage)
	}
	next := p.byID("next")
	if next == nil {
		t.Fatal("the first page has no link to the next")
	}
	p = w.okPage(t, aViewerNow, attr(next, "href"))
	if got := rowIDs(p); !slices.Equal(got, ids[blockersPerPage:]) {
		t.Errorf("second page = %v, want the last blocker", got)
	}
	if p.byID("next") != nil || p.byID("prev") == nil {
		t.Errorf("the last page has a next link, or no link back")
	}
	for _, bad := range []string{"-1", "x", "52"} {
		if rec := w.get(t, aViewerNow, "/board/blockers?customer=local&from="+bad); rec.Code != http.StatusBadRequest {
			t.Errorf("from=%s = %d, want 400", bad, rec.Code)
		}
	}
}

// The board's pages for a customer need one the broker knows.
func TestBlockersPageNeedsAKnownCustomer(t *testing.T) {
	w := newWorld(t)
	rec := w.get(t, aViewerNow, "/board/blockers")
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/board" {
		t.Errorf("no customer = %d to %q, want 303 to /board", rec.Code, rec.Header().Get("Location"))
	}
	for _, c := range []string{"nobody", strings.Repeat("x", 2000)} {
		if rec := w.get(t, aViewerNow, "/board/blockers?customer="+c); rec.Code != http.StatusNotFound {
			t.Errorf("customer %.10s... = %d, want 404", c, rec.Code)
		}
	}
	if rec := serveWeb(t, aViewerNow, http.MethodGet, "/board/blockers?customer=local", nil); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("a broker with no log = %d, want 503", rec.Code)
	}
}
