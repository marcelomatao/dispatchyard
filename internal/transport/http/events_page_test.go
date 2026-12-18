package httptransport

import (
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// eventSeqs returns the sequence numbers of the events table's rows, in
// order.
func eventSeqs(t *testing.T, p page) []uint64 {
	t.Helper()
	var out []uint64
	for _, tr := range p.all("tr") {
		if s, ok := strings.CutPrefix(attr(tr, "id"), "event-"); ok {
			n, err := strconv.ParseUint(s, 10, 64)
			if err != nil {
				t.Fatalf("row id %q", attr(tr, "id"))
			}
			out = append(out, n)
		}
	}
	return out
}

func seqRange(from, to uint64) []uint64 {
	var out []uint64
	for s := from; s >= to; s-- {
		out = append(out, s)
	}
	return out
}

// The timeline shows a customer's events newest first, by their clear
// fields, fifty to a page, with links to older and newer pages.
func TestEventsPage(t *testing.T) {
	w := newWorld(t)
	s := w.register(t, "local", "build-bot", "")
	for i := range eventsPerPage + 4 {
		w.raise(t, "local", blockerInput(s, fmt.Sprintf("Question %d?", i)))
	}
	w.register(t, "acme", "acme-bot", "")
	head := uint64(eventsPerPage + 5) // the registration and the blockers

	p := w.okPage(t, aViewerNow, "/board/events?customer=local")
	if got, want := eventSeqs(t, p), seqRange(head, head-eventsPerPage+1); !slices.Equal(got, want) {
		t.Fatalf("first page = %v, want %v", got, want)
	}
	newest := textOf(p.byID(fmt.Sprintf("event-%d", head)))
	for _, want := range []string{strconv.FormatUint(head, 10), "dispatchyard.blocker.raised", "agent:build-bot", "2026-12-18 09:00 UTC"} {
		if !strings.Contains(newest, want) {
			t.Errorf("the newest event's row %q does not show %q", newest, want)
		}
	}
	if strings.Contains(p.text(), "Question") {
		t.Error("the timeline shows what an event's data holds")
	}
	if p.byID("newer") != nil {
		t.Error("the first page links to newer events")
	}
	older := p.byID("older")
	if older == nil {
		t.Fatal("no link to older events")
	}
	p = w.okPage(t, aViewerNow, attr(older, "href"))
	if got, want := eventSeqs(t, p), seqRange(head-eventsPerPage, 1); !slices.Equal(got, want) {
		t.Errorf("older page = %v, want %v", got, want)
	}
	if p.byID("older") != nil || p.byID("newer") == nil {
		t.Error("the oldest page links to older events, or not back")
	}
	newer := w.okPage(t, aViewerNow, attr(p.byID("newer"), "href"))
	if got := eventSeqs(t, newer); len(got) != eventsPerPage || got[0] != head {
		t.Errorf("back to the newest page = %v", got)
	}

	for _, bad := range []string{"0", "-1", "x", strconv.FormatUint(head+2, 10)} {
		if rec := w.get(t, aViewerNow, "/board/events?customer=local&before="+bad); rec.Code != http.StatusBadRequest {
			t.Errorf("before=%s = %d, want 400", bad, rec.Code)
		}
	}
	if got := eventSeqs(t, w.okPage(t, aViewerNow, "/board/events?customer=acme")); !slices.Equal(got, []uint64{1}) {
		t.Errorf("acme's events = %v, want its one", got)
	}
	if got := eventSeqs(t, w.okPage(t, aViewerNow, "/board/events?customer=local&before=1")); len(got) != 0 {
		t.Errorf("before the first event = %v, want none", got)
	}
	if rec := serveWeb(t, aViewerNow, http.MethodGet, "/board/events?customer=local", nil); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("a broker with no log = %d, want 503", rec.Code)
	}
}
