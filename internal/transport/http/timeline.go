package httptransport

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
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

// events shows a page of a customer's log, newest first (see listEvents).
func (b *board) events(w http.ResponseWriter, r *http.Request) {
	c, ok := b.customerOf(w, r)
	if !ok {
		return
	}
	if b.Events == nil {
		b.fail(w, r, http.StatusServiceUnavailable, "Not available: this broker keeps no event log.")
		return
	}
	var before uint64
	if s := r.URL.Query().Get("before"); s != "" {
		n, err := strconv.ParseUint(s, 10, 64)
		if err != nil || n < 1 {
			b.fail(w, r, http.StatusBadRequest, "That page is not one the timeline gave.")
			return
		}
		before = n
	}
	// Only the newest page follows the log: an older one stays as it is.
	var live string
	if before == 0 {
		var err error
		if live, err = b.liveURL(r.Context(), c, url.Values{"view": {liveEvents}}); err != nil {
			b.internal(w, r, "log not followed", err)
			return
		}
	}
	out, err := b.listEvents(r.Context(), c, before)
	switch {
	case errors.Is(err, errNotAPage):
		b.fail(w, r, http.StatusBadRequest, "That page is not one the timeline gave.")
		return
	case err != nil:
		b.internal(w, r, "log not read", err)
		return
	}
	b.render(w, r, http.StatusOK, "events", view{Title: "Events", Customer: c, Page: out, Live: live})
}

// errNotAPage is a page a list never gave.
var errNotAPage = errors.New("not a page the list gave")

// listEvents returns a page of customer c's log, newest first: the events
// before the sequence number before, or the newest ones when it is zero.
// Each shows its sequence number, time, type, subject and actor; what its
// data holds, sealed or not, is never shown. A before past the log's end
// is errNotAPage.
func (b *board) listEvents(ctx context.Context, c eventlog.CustomerID, before uint64) (eventsPage, error) {
	head, err := b.Events.Head(ctx, c)
	if err != nil {
		return eventsPage{}, fmt.Errorf("read the log's head: %w", err)
	}
	switch {
	case before == 0:
		before = head.Seq + 1
	case before > head.Seq+1:
		return eventsPage{}, errNotAPage
	}
	var out eventsPage
	if before > 1 {
		from := max(before, eventsPerPage+1) - eventsPerPage
		evs, err := b.Events.Read(ctx, c, from, int(before-from)) //nolint:gosec // at most eventsPerPage
		if err != nil {
			return eventsPage{}, fmt.Errorf("read the log: %w", err)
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
	return out, nil
}

// eventsHref is the address of customer c's events before seq.
func eventsHref(c string, before uint64) string {
	return "/board/events?" + url.Values{"customer": {c}, "before": {strconv.FormatUint(before, 10)}}.Encode()
}
