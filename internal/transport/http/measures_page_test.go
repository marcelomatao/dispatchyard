package httptransport

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/measures"
)

// rowOfMeasure returns the text of the measures table's row for key.
func rowOfMeasure(t *testing.T, p page, key string) string {
	t.Helper()
	tr := p.byID("measure-" + key)
	if tr == nil {
		t.Fatalf("no row for %s:\n%s", key, p.text())
	}
	return strings.Join(strings.Fields(textOf(tr)), " ")
}

// The measures page shows each of the seven measures with its value, how
// many items it stands on, the window and the way it should move; a
// measure the log has no events for yet says so and names what will feed
// it.
func TestMeasuresPage(t *testing.T) {
	w := newWorld(t)
	first := w.raiseSimple(t, "C", "Ship it?", 0)
	second := w.raiseSimple(t, "C", "Merge it?", 0)
	w.clock.Advance(10 * time.Minute)
	w.answerAs(t, first)
	w.clock.Advance(20 * time.Minute)
	w.answerAs(t, second)
	w.clock.Advance(time.Minute)

	p := w.okPage(t, aViewerNow, "/board/measures?customer=local")
	for key, want := range map[string][]string{
		measures.BlockedTime: {"Median time an agent sits blocked", "20m", "2 blockers answered",
			"2026-11-18 09:31 UTC", "2026-12-18 09:31 UTC", "down"},
		measures.AnsweredWithoutPerson: {"answered without a person", "0%", "2 answers", "up"},
		measures.AnswersReversed:       {"answers later reversed", "0%", "2 answers", "down"},
		measures.SessionsKilledForMemory: {"killed for memory", "no data yet", "session-ended events",
			"zero"},
		measures.CoordinationCalls: {"Model calls an hour", "no data yet", "model calls recorded"},
		measures.QuotaUnused:       {"quota left unused", "no data yet"},
		measures.MachineUseQueued:  {"Machine use while work is queued", "no data yet", "up"},
	} {
		row := rowOfMeasure(t, p, key)
		for _, s := range want {
			if !strings.Contains(row, s) {
				t.Errorf("%s's row %q does not show %q", key, row, s)
			}
		}
	}
	if strings.Contains(p.text(), "Ship it?") {
		t.Error("the measures page shows a blocker's question")
	}

	// Another customer, and a shorter window, have no answers to count:
	// no value, which is not zero.
	for _, target := range []string{"/board/measures?customer=acme", "/board/measures?customer=local&days=1"} {
		w.clock.Advance(25 * time.Hour)
		row := rowOfMeasure(t, w.okPage(t, aViewerNow, target), measures.BlockedTime)
		if !strings.Contains(row, "no value") || !strings.Contains(row, "0 blockers answered") ||
			strings.Contains(row, "no data yet") {
			t.Errorf("%s: blocked time %q, want no value over 0 blockers", target, row)
		}
	}
	row := rowOfMeasure(t, w.okPage(t, aViewerNow, "/board/measures?customer=local&days=7"), measures.BlockedTime)
	if !strings.Contains(row, "20m") || !strings.Contains(row, "2026-12-13 11:31 UTC") {
		t.Errorf("a 7-day window: blocked time %q, want 20m from 2026-12-13 11:31 UTC", row)
	}

	for _, bad := range []string{"0", "-1", "x", "367"} {
		if rec := w.get(t, aViewerNow, "/board/measures?customer=local&days="+bad); rec.Code != http.StatusBadRequest {
			t.Errorf("days=%s = %d, want 400", bad, rec.Code)
		}
	}
	if rec := w.get(t, aViewerNow, "/board/measures?customer=nobody"); rec.Code != http.StatusNotFound {
		t.Errorf("an unknown customer = %d, want 404", rec.Code)
	}
	if rec := serveWeb(t, aViewerNow, http.MethodGet, "/board/measures?customer=local", nil); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("a broker with no log = %d, want 503", rec.Code)
	}
}

// One answered blocker is counted as one blocker, not one "blockers".
func TestMeasuresPageCountsOneInTheSingular(t *testing.T) {
	w := newWorld(t)
	only := w.raiseSimple(t, "C", "Ship it?", 0)
	w.clock.Advance(10 * time.Minute)
	w.answerAs(t, only)
	w.clock.Advance(time.Minute)

	p := w.okPage(t, aViewerNow, "/board/measures?customer=local")
	if row := rowOfMeasure(t, p, measures.BlockedTime); !strings.Contains(row, "1 blocker answered") {
		t.Errorf("blocked time's row %q, want 1 blocker answered", row)
	}
	if row := rowOfMeasure(t, p, measures.AnsweredWithoutPerson); !strings.Contains(row, "1 answer ") {
		t.Errorf("answered without a person's row %q, want 1 answer", row)
	}
	if rec := serveWeb(t, aViewerNow, http.MethodGet, "/board/measures?customer=local", nil); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("a broker with no log = %d, want 503", rec.Code)
	}
}

// Every page about a customer links to its measures.
func TestBoardNavigationLinksToMeasures(t *testing.T) {
	w := newWorld(t)
	p := w.okPage(t, aViewerNow, "/board/agents?customer=acme")
	for _, a := range p.all("a") {
		if attr(a, "href") == "/board/measures?customer=acme" {
			return
		}
	}
	t.Errorf("no link to the measures on the agents page:\n%s", p.text())
}
