package httptransport

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/blocker"
)

// anOperatorNow is an operator up to level C, signed in at the board
// tests' start.
var anOperatorNow = person("ana@example.test", []string{"dy-operators"}, boardNow)

// detailOf returns the text of the element with id on p, or fails.
func detailOf(t *testing.T, p page, id string) string {
	t.Helper()
	n := p.byID(id)
	if n == nil {
		t.Fatalf("the page has no #%s:\n%s", id, p.text())
	}
	return textOf(n)
}

// A blocker's page shows what the agent asked, with its options, what it
// holds up and its evidence, and the clear fields.
func TestBlockerPageShowsTheBlocker(t *testing.T) {
	w := newWorld(t)
	deadline := boardNow.Add(time.Hour).Format(time.RFC3339)
	source, kind, repo := "https://ci.example.test/runs/42", "roll-back", "acme/<b>shop</b>"
	id := w.raise(t, "local", blocker.Input{
		Question: "Roll back release 1.2?", Options: []string{"roll back", "keep it"}, Level: "C",
		HoldsUp: "the 1.2 release", Deadline: &deadline, Kind: &kind, Repo: &repo,
		Evidence: []blocker.EvidenceInput{{
			SeenAt: boardNow.Add(-time.Minute).Format(time.RFC3339), Text: "error rate 4%", Source: &source,
		}},
	})
	p := w.okPage(t, aViewerNow, "/board/blockers/"+id+"?customer=local")
	for el, want := range map[string]string{
		"question": "Roll back release 1.2?",
		"level":    "C",
		"agent":    "build-bot",
		"state":    "open",
		"holds-up": "the 1.2 release",
		"kind":     kind,
		"repo":     repo,
		"options":  "roll back keep it",
		"deadline": "2026-12-18 10:00 UTC",
		"evidence": "2026-12-18 08:59 UTC error rate 4% " + source,
	} {
		if got := detailOf(t, p, el); got != want {
			t.Errorf("#%s = %q, want %q", el, got, want)
		}
	}
	if p.byID("answer") != nil {
		t.Error("the page shows an answer to an open blocker")
	}
}

// Evidence is plain text: a link in it is shown, but not as a link, and
// markup in it is shown as written.
func TestBlockerPageShowsEvidenceAsPlainText(t *testing.T) {
	w := newWorld(t)
	text := `see https://evil.example/x and <a href="https://evil.example/y">here</a><img src=x onerror=alert(1)>`
	source := `javascript:alert(1)//https://evil.example/z`
	id := w.raise(t, "local", blocker.Input{
		Question: "Merge?", Options: []string{"yes", "no"}, Level: "D",
		Evidence: []blocker.EvidenceInput{{SeenAt: boardNow.Add(-time.Minute).Format(time.RFC3339), Text: text, Source: &source}},
	})
	rec := w.get(t, aViewerNow, "/board/blockers/"+id+"?customer=local")
	p := parsePage(t, rec.Body.String())
	checkNoInlineCode(t, p)
	evidence := p.byID("evidence")
	if evidence == nil {
		t.Fatalf("no evidence:\n%s", rec.Body)
	}
	if len(elements(evidence, "a")) != 0 || len(elements(evidence, "img")) != 0 {
		t.Errorf("the evidence holds a link or an image:\n%s", rec.Body)
	}
	if got := textOf(evidence); !strings.Contains(got, text) || !strings.Contains(got, source) {
		t.Errorf("the evidence = %q, want its text and source as written", got)
	}
	for _, a := range p.all("a") {
		if strings.Contains(attr(a, "href"), "evil.example") {
			t.Errorf("a link to %q", attr(a, "href"))
		}
	}
}

// An answered blocker's page shows the answer, who gave it and how they
// signed in.
func TestBlockerPageShowsTheAnswer(t *testing.T) {
	w := newWorld(t)
	id := w.raiseSimple(t, "C", "Roll back?", 0)
	w.answerAs(t, id)
	p := w.okPage(t, aViewerNow, "/board/blockers/"+id+"?customer=local")
	got := detailOf(t, p, "answer")
	for _, want := range []string{"yes", "the tests pass", "ana@example.test", "person", "oidc", "2026-12-18 09:00 UTC"} {
		if !strings.Contains(got, want) {
			t.Errorf("#answer = %q, want it to hold %q", got, want)
		}
	}
	if detailOf(t, p, "state") != "answered" || p.byID("answer-link") != nil {
		t.Errorf("an answered blocker is not shown as answered, or offers to answer it again")
	}
}

// The page offers the answer form to those whose roles let them answer
// the blocker's level, and only while it is open.
func TestBlockerPageOffersToAnswer(t *testing.T) {
	w := newWorld(t)
	c := w.raiseSimple(t, "C", "Roll back?", 0)
	d := w.raiseSimple(t, "D", "Ship it?", 0)
	late := w.raiseSimple(t, "C", "Tag it?", time.Minute)
	w.clock.Advance(time.Minute)
	admin := person("root@example.test", []string{"dy-admins"}, boardNow)
	for _, tc := range []struct {
		who  fakeSignIn
		id   string
		want bool
	}{
		{anOperatorNow, c, true},
		{anOperatorNow, d, false}, // up to C only
		{anOperatorNow, late, false},
		{aViewerNow, c, false},
		{admin, c, false},
	} {
		p := w.okPage(t, tc.who, "/board/blockers/"+tc.id+"?customer=local")
		link := p.byID("answer-link")
		if (link != nil) != tc.want {
			t.Errorf("%s on %s: answer link %v, want %v", tc.who.session.Email, tc.id, link != nil, tc.want)
		}
		if link != nil && attr(link, "href") != "/board/blockers/"+tc.id+"/answer?customer=local" {
			t.Errorf("answer link = %q", attr(link, "href"))
		}
	}
}

func TestBlockerPageRefusals(t *testing.T) {
	w := newWorld(t)
	id := w.raiseSimple(t, "C", "Roll back?", 0)
	for target, want := range map[string]int{
		"/board/blockers/blk_nope?customer=local":  http.StatusNotFound,
		"/board/blockers/" + id + "?customer=acme": http.StatusNotFound, // another customer's
		"/board/blockers/" + id:                    http.StatusSeeOther,
	} {
		if rec := w.get(t, aViewerNow, target); rec.Code != want {
			t.Errorf("GET %s = %d, want %d", target, rec.Code, want)
		}
	}
	if err := w.keys.DestroyKey(t.Context(), "local"); err != nil {
		t.Fatal(err)
	}
	if rec := w.get(t, aViewerNow, "/board/blockers/"+id+"?customer=local"); rec.Code != http.StatusGone {
		t.Errorf("a blocker whose key is destroyed = %d, want 410", rec.Code)
	}
}
