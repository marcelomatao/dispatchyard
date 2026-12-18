package httptransport

import (
	"cmp"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/blocker"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/sealing"
)

// blockersPerPage is how many blockers the list shows at once.
const blockersPerPage = 50

// The states a blocker is in, as the list filters by them.
const (
	stateOpen         = "open"
	stateAnswered     = "answered"
	statePastDeadline = "past-deadline"
	stateAll          = "all"
)

// stamp is a time as the pages show it: in UTC, and in a machine form the
// script turns into the reader's own zone.
type stamp struct {
	ISO, Text string
}

// stampOf returns t as a stamp, or nil for the zero time.
func stampOf(t time.Time) *stamp {
	if t.IsZero() {
		return nil
	}
	t = t.UTC()
	return &stamp{ISO: t.Format(time.RFC3339), Text: t.Format("2006-01-02 15:04 UTC")}
}

// blockerRow is one blocker in the list.
type blockerRow struct {
	ID, Href, Agent, Level, Question, State string
	Raised, Deadline                        *stamp
}

// stateLink is one state the list can be filtered by.
type stateLink struct {
	Name, Href string
	Current    bool
}

// blockersPage is the list of a customer's blockers.
type blockersPage struct {
	States     []stateLink
	Rows       []blockerRow
	Prev, Next string
}

// blockers lists a page of a customer's blockers in one state, open by
// default: the highest level first, then the soonest deadline, none last,
// then in the order they were raised. Each shows its question, opened.
func (b *board) blockers(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	state := cmp.Or(q.Get("state"), stateOpen)
	if !slices.Contains([]string{stateOpen, stateAnswered, statePastDeadline, stateAll}, state) {
		b.fail(w, r, http.StatusBadRequest, "No such state: the states are open, answered, past-deadline and all.")
		return
	}
	c, ok := b.blockersOf(w, r)
	if !ok {
		return
	}
	all, err := b.Blockers.Blockers(r.Context(), c)
	if err != nil {
		b.internal(w, r, "blockers not read", err)
		return
	}
	now := b.now()
	all = slices.DeleteFunc(all, func(s blocker.Status) bool {
		return state != stateAll && stateOf(s, now) != state
	})
	slices.SortStableFunc(all, func(x, y blocker.Status) int {
		return cmp.Or(cmp.Compare(y.Level, x.Level), compareDeadlines(x.Deadline, y.Deadline), cmp.Compare(x.Seq, y.Seq))
	})
	from, ok := pageStart(q.Get("from"), len(all))
	if !ok {
		b.fail(w, r, http.StatusBadRequest, "That page is not one the list gave.")
		return
	}
	shown := all[from:min(from+blockersPerPage, len(all))]
	out := blockersPage{}
	listHref := func(state string, from int) string {
		v := url.Values{"customer": {string(c)}, "state": {state}}
		if from > 0 {
			v.Set("from", strconv.Itoa(from))
		}
		return "/board/blockers?" + v.Encode()
	}
	for _, s := range []string{stateOpen, stateAnswered, statePastDeadline, stateAll} {
		out.States = append(out.States, stateLink{Name: s, Href: listHref(s, 0), Current: s == state})
	}
	if from > 0 {
		out.Prev = listHref(state, max(from-blockersPerPage, 0))
	}
	if from+blockersPerPage < len(all) {
		out.Next = listHref(state, from+blockersPerPage)
	}
	for _, s := range shown {
		row := blockerRow{
			ID: s.ID, Href: blockerHref(c, s.ID), Agent: s.Agent, Level: s.Level.String(),
			State: stateOf(s, now), Raised: stampOf(s.RaisedAt), Deadline: stampOf(s.Deadline),
		}
		bl, _, err := b.Blockers.Blocker(r.Context(), c, s.ID)
		switch {
		case errors.Is(err, sealing.ErrKeyDestroyed):
			row.Question = "(its text can no longer be opened: the customer's key is destroyed)"
		case err != nil:
			b.internal(w, r, "blocker not opened", err)
			return
		default:
			row.Question = bl.Question
		}
		out.Rows = append(out.Rows, row)
	}
	b.render(w, r, http.StatusOK, "blockers", view{Title: "Blockers", Customer: c, Page: out})
}

// blockersOf returns the customer the request names, once it is known and
// the broker reads blockers, or answers the request itself and returns
// false.
func (b *board) blockersOf(w http.ResponseWriter, r *http.Request) (eventlog.CustomerID, bool) {
	c, ok := b.customerOf(w, r)
	if ok && b.Blockers == nil {
		b.fail(w, r, http.StatusServiceUnavailable, "Not available: this broker reads no blockers.")
		return "", false
	}
	return c, ok
}

// blockerHref is the address of customer c's blocker id on the board.
func blockerHref(c eventlog.CustomerID, id string) string {
	return "/board/blockers/" + url.PathEscape(id) + "?" + url.Values{"customer": {string(c)}}.Encode()
}

// pageStart reads a list's "from" parameter: the offset of a page's first
// item, zero when empty, and within the list's n items.
func pageStart(s string, n int) (int, bool) {
	if s == "" {
		return 0, true
	}
	from, err := strconv.Atoi(s)
	if err != nil || from < 0 || from > n {
		return 0, false
	}
	return from, true
}

// stateOf is where s stands at now: a blocker whose deadline has come can
// no longer be answered.
func stateOf(s blocker.Status, now time.Time) string {
	switch {
	case s.AnswerSeq != 0:
		return stateAnswered
	case !s.Deadline.IsZero() && !now.Before(s.Deadline):
		return statePastDeadline
	}
	return stateOpen
}

// compareDeadlines orders deadlines soonest first, none last.
func compareDeadlines(x, y time.Time) int {
	switch {
	case x.IsZero() == y.IsZero():
		return x.Compare(y)
	case x.IsZero():
		return 1
	}
	return -1
}
