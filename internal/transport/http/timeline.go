package httptransport

import (
	"net/http"
	"net/url"
	"slices"
	"strconv"
)

// eventsPerPage is how many events the timeline shows at once.
const eventsPerPage = 50

// eventRow is one event as the timeline shows it: its clear fields, never
// its data.
type eventRow struct {
	Seq                  uint64
	Type, Subject, Actor string
	Time                 *stamp
}

// eventsPage is a page of a customer's events, newest first.
type eventsPage struct {
	Rows         []eventRow
	Older, Newer string
}

// events shows a page of a customer's log, newest first: the events
// before the "before" sequence number, or the newest ones. Each shows its
// sequence number, time, type, subject and actor; what its data holds,
// sealed or not, is never shown.
func (b *board) events(w http.ResponseWriter, r *http.Request) {
	c, ok := b.customerOf(w, r)
	if !ok {
		return
	}
	if b.Events == nil {
		b.fail(w, r, http.StatusServiceUnavailable, "Not available: this broker keeps no event log.")
		return
	}
	head, err := b.Events.Head(r.Context(), c)
	if err != nil {
		b.internal(w, r, "log head not read", err)
		return
	}
	before := head.Seq + 1
	if s := r.URL.Query().Get("before"); s != "" {
		n, err := strconv.ParseUint(s, 10, 64)
		if err != nil || n < 1 || n > head.Seq+1 {
			b.fail(w, r, http.StatusBadRequest, "That page is not one the timeline gave.")
			return
		}
		before = n
	}
	var out eventsPage
	if before > 1 {
		from := max(before, eventsPerPage+1) - eventsPerPage
		evs, err := b.Events.Read(r.Context(), c, from, int(before-from)) //nolint:gosec // at most eventsPerPage
		if err != nil {
			b.internal(w, r, "log not read", err)
			return
		}
		for _, e := range slices.Backward(evs) {
			out.Rows = append(out.Rows, eventRow{
				Seq: e.Seq, Type: e.Type, Subject: e.Subject, Actor: e.Actor, Time: stampOf(e.Time),
			})
		}
		if from > 1 {
			out.Older = eventsHref(string(c), from)
		}
	}
	if before <= head.Seq {
		out.Newer = eventsHref(string(c), min(before+eventsPerPage, head.Seq+1))
	}
	b.render(w, r, http.StatusOK, "events", view{Title: "Events", Customer: c, Page: out})
}

// eventsHref is the address of customer c's events before seq.
func eventsHref(c string, before uint64) string {
	return "/board/events?" + url.Values{"customer": {c}, "before": {strconv.FormatUint(before, 10)}}.Encode()
}
