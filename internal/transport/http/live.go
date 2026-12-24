package httptransport

import (
	"cmp"
	"context"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/feed"
	"github.com/marcelomatao/dispatchyard/internal/identity/role"
)

// livePath is where a board page follows its customer's log.
const livePath = "/board/live"

// The views the live route renders, each a section of the page of the
// same name.
const (
	liveBlockers = "blockers"
	liveAgents   = "agents"
	liveEvents   = "events"
	liveMachines = "machines"
	liveLeases   = "leases"
)

// liveQuery is what a live request asks for, checked.
type liveQuery struct {
	view  string
	state string        // the blockers' state
	from  int           // the blockers' page
	token string        // the person's form token, which the leases' forms post
	who   role.Identity // the person, whose answers the leases' forms offer
}

// live streams one section of a customer's page as the customer's log
// moves: each message is the section rendered again, as the page renders
// it, and its id the position in the log it shows (see cursor), which a
// browser sends back as Last-Event-ID, or after=, to resume. The blockers
// list is also rendered again at the heartbeat after a deadline passes.
func (b *board) live(w http.ResponseWriter, r *http.Request) {
	if b.stream == nil || b.stream.opts.Log == nil {
		plainError(w, "not available: this broker serves no live updates", http.StatusServiceUnavailable)
		return
	}
	q, err := parseLive(r.URL.Query())
	if err != nil {
		plainError(w, err.Error(), http.StatusBadRequest)
		return
	}
	c, ok := b.customerOf(w, r)
	if !ok {
		return
	}
	if (q.view == liveBlockers && b.Blockers == nil) || (q.view == liveAgents && b.Sessions == nil) ||
		(q.view == liveEvents && b.Events == nil) || (q.view == liveMachines && b.Resources == nil) ||
		(q.view == liveLeases && b.Leases == nil) {
		plainError(w, "not available: this broker keeps no "+q.view, http.StatusServiceUnavailable)
		return
	}
	q.token = formToken(r)
	q.who, _ = role.FromContext(r.Context())
	id, _ := role.FromContext(r.Context()) // requireRole put it there
	release, ok := b.stream.enter(streamerOf(id))
	if !ok {
		plainError(w, fmt.Sprintf("you have the most event streams open that you may (%d): end one first",
			b.stream.opts.MaxOpen), http.StatusTooManyRequests)
		return
	}
	defer release()
	from, code, err := streamStart(r, b.stream.opts.Log, []eventlog.CustomerID{c})
	switch {
	case code == http.StatusInternalServerError:
		b.log.ErrorContext(r.Context(), "live updates failed", "err", err)
		plainError(w, "internal error", code)
		return
	case err != nil:
		plainError(w, err.Error(), code)
		return
	}
	b.stream.run(w, r, b.liveSource(c, q, from))
}

// liveURL returns the address of the live route for the view q names of
// customer c's page, or "" when the board is not live. It reads where c's
// log is now, which the stream starts after: read it before the page's
// data, so the browser misses nothing between the page and the stream.
func (b *board) liveURL(ctx context.Context, c eventlog.CustomerID, q url.Values) (string, error) {
	if b.stream == nil || b.stream.opts.Log == nil {
		return "", nil
	}
	head, err := b.stream.opts.Log.Head(ctx, c)
	if err != nil {
		return "", fmt.Errorf("read the head of %s's log: %w", c, err)
	}
	q.Set("customer", string(c))
	q.Set("after", cursor{c: head.Seq}.String())
	return livePath + "?" + q.Encode(), nil
}

// parseLive checks a live request's parameters.
func parseLive(v url.Values) (liveQuery, error) {
	for k := range v {
		if !slices.Contains([]string{"customer", "view", "state", "from", "after"}, k) {
			return liveQuery{}, fmt.Errorf("unknown parameter %q: the live route takes customer, view, "+
				"state, from and after", k)
		}
	}
	q := liveQuery{view: v.Get("view")}
	switch q.view {
	case liveBlockers:
		q.state = cmp.Or(v.Get("state"), stateOpen)
		if !slices.Contains([]string{stateOpen, stateAnswered, statePastDeadline, stateAll}, q.state) {
			return liveQuery{}, fmt.Errorf("no such state: the states are open, answered, past-deadline and all")
		}
		from, ok := pageStart(v.Get("from"), math.MaxInt)
		if !ok {
			return liveQuery{}, fmt.Errorf("from is not a page the list gave")
		}
		q.from = from
	case liveAgents, liveEvents, liveMachines, liveLeases:
		if v.Has("state") || v.Has("from") {
			return liveQuery{}, fmt.Errorf("state and from are the blockers' alone")
		}
	default:
		return liveQuery{}, fmt.Errorf("no such view: the views are blockers, agents, leases, machines and events")
	}
	return q, nil
}

// liveSource follows customer c's log from from for the view q asks for.
func (b *board) liveSource(c eventlog.CustomerID, q liveQuery, from cursor) streamSource {
	log := b.stream.opts.Log
	var kinds []string
	var render func(ctx context.Context) (string, error)
	switch q.view {
	case liveBlockers:
		kinds = []string{"blocker", "answer"}
	case liveAgents:
		kinds = []string{"agent"}
		render = func(ctx context.Context) (string, error) {
			p, err := b.listAgents(ctx, c)
			if err != nil {
				return "", err
			}
			return renderSection("agents", "agent-list", p)
		}
	case liveMachines:
		// Reports are no kind a follower may ask for, so every event
		// renders the machines again.
		render = func(ctx context.Context) (string, error) {
			p, err := b.listMachines(ctx, c)
			if err != nil {
				return "", err
			}
			return renderSection("machines", "machine-list", p)
		}
	case liveLeases:
		// A report moves the queue as much as a lease does, so every
		// event renders the leases again.
		render = func(ctx context.Context) (string, error) {
			p, err := b.listLeases(ctx, c, q.token, mayAnswerFor(q.who))
			if err != nil {
				return "", err
			}
			return renderSection("leases", "lease-list", p)
		}
	default:
		render = func(ctx context.Context) (string, error) {
			p, err := b.listEvents(ctx, c, 0)
			if err != nil {
				return "", err
			}
			return renderSection("events", "event-list", p)
		}
	}
	src := streamSource{
		from: from,
		follow: func(ctx context.Context, c eventlog.CustomerID, pos uint64, send feed.Send) (uint64, error) {
			if kinds == nil {
				return feed.FollowAll(ctx, log, c, pos, streamLimits, send)
			}
			return feed.Follow(ctx, log, c, pos, kinds, streamLimits, send)
		},
	}
	if q.view == liveBlockers {
		// next is when the list changes with time alone; zero, until the
		// list is first rendered, it is not known.
		var next time.Time
		known := false
		render = func(ctx context.Context) (string, error) {
			l, err := b.listBlockers(ctx, c, q.state, q.from)
			if err != nil {
				return "", err
			}
			next, known = l.next, true
			return renderSection("blockers", "blocker-list", l.page)
		}
		src.tick = func(ctx context.Context, id string) (string, error) {
			if known && (next.IsZero() || b.now().Before(next)) {
				return "", nil
			}
			s, err := render(ctx)
			return sseMessage(id, s), err
		}
	}
	src.messages = func(ctx context.Context, read []streamed) (string, error) {
		s, err := render(ctx)
		return sseMessage(read[len(read)-1].id, s), err
	}
	return src
}

// lineEnds are the ends of a line in a server-sent stream.
var lineEnds = strings.NewReplacer("\r\n", "\n", "\r", "\n")

// sseMessage returns a server-sent message of id and data, each line of
// data its own field. A client ends a line at CR, LF or CRLF, so each of
// them ends one here, and no text in data can start a field of its own:
// a client joins the lines with LF, as an HTML parser reads a CR.
func sseMessage(id, data string) string {
	var b strings.Builder
	b.WriteString("id: " + id + "\n")
	for line := range strings.SplitSeq(lineEnds.Replace(data), "\n") {
		b.WriteString("data: " + line + "\n")
	}
	b.WriteString("\n")
	return b.String()
}
