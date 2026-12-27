package httptransport

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/customer"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/feed"
	"github.com/marcelomatao/dispatchyard/internal/identity/role"
)

// EventsPath is where the event stream is served.
const EventsPath = "/events/v1"

// DefaultMaxOpen is how many streams one caller may have open at once when
// EventsOptions.MaxOpen is zero.
const DefaultMaxOpen = 4

// DefaultHeartbeat is how often a quiet event stream sends a comment, so
// proxies and clients see the connection is alive.
const DefaultHeartbeat = 15 * time.Second

// DefaultMaxAge is how long a stream goes on when EventsOptions.MaxAge is
// zero.
const DefaultMaxAge = 15 * time.Minute

// streamLimits are how one follower of a stream reads its customer's log:
// the same pages and bounds as the MCP subscribe tool. The wait only says
// how often a quiet follower reads again; the stream goes on regardless.
var streamLimits = feed.Limits{Page: 100, MaxEvents: 100, MaxScan: 1000, Wait: 25 * time.Second}

// StreamCustomers says which customers' events a caller may read: as on the
// admin API, the customers the broker knows. *customer.Service is one.
type StreamCustomers interface {
	List(ctx context.Context) ([]customer.Customer, error)
}

// EventsOptions configure NewEventsHandler.
type EventsOptions struct {
	// Log is the event log the stream reads. Nil answers 503.
	Log eventlog.Store
	// Customers are the customers a caller may follow. Nil answers 503.
	Customers StreamCustomers
	// MaxOpen is how many streams one caller may have open at once; zero
	// means DefaultMaxOpen.
	MaxOpen int
	// Heartbeat is how often a stream sends a comment; zero means
	// DefaultHeartbeat.
	Heartbeat time.Duration
	// MaxAge is how long a stream goes on at most, and no longer than its
	// caller's sign-in; zero means DefaultMaxAge. The client then opens it
	// again after the last id it read, and is checked again as it does.
	MaxAge time.Duration
	// Logger receives why streams failed in the broker. Nil discards it.
	Logger *slog.Logger

	// ticker, when set, makes the heartbeat ticks, for tests.
	ticker func(time.Duration) (<-chan time.Time, func())
	// timer, when set, makes the tick that ends a stream, for tests.
	timer func(time.Duration) (<-chan time.Time, func())
	// now, when set, is the clock a sign-in's end is read by, for tests.
	now func() time.Time
}

// EventStream serves the event stream: the events of the kinds and customers a
// caller asks for, as server-sent events whose data is one CloudEvent
// each (see feed.CloudEventOf) and whose id is the stream's cursor. Close
// ends the streams it serves.
type EventStream struct {
	opts EventsOptions
	log  *slog.Logger

	closeOnce sync.Once
	closed    chan struct{}

	mu   sync.Mutex
	open map[streamer]int // the streams open per caller
}

// streamer names a caller for the bound on open streams: by how they
// signed in when that is known, since two people may share a name.
type streamer struct {
	signIn role.SignIn
	name   string
}

func streamerOf(id role.Identity) streamer {
	if s, ok := id.SignIn(); ok {
		return streamer{signIn: role.SignIn{Method: s.Method, Issuer: s.Issuer, Subject: s.Subject}}
	}
	return streamer{name: id.Name}
}

// NewEventsHandler returns the event stream's handler. It serves a caller
// the request's context names (see role.NewContext) whose roles allow
// role.Events; whoever serves it checks who that is first.
func NewEventsHandler(opts EventsOptions) *EventStream {
	if opts.Heartbeat <= 0 {
		opts.Heartbeat = DefaultHeartbeat
	}
	if opts.MaxOpen <= 0 {
		opts.MaxOpen = DefaultMaxOpen
	}
	if opts.MaxAge <= 0 {
		opts.MaxAge = DefaultMaxAge
	}
	if opts.now == nil {
		opts.now = time.Now
	}
	if opts.timer == nil {
		opts.timer = func(d time.Duration) (<-chan time.Time, func()) {
			t := time.NewTimer(d)
			return t.C, func() { t.Stop() }
		}
	}
	if opts.ticker == nil {
		opts.ticker = func(d time.Duration) (<-chan time.Time, func()) {
			t := time.NewTicker(d)
			return t.C, t.Stop
		}
	}
	log := opts.Logger
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return &EventStream{opts: opts, log: log, closed: make(chan struct{}), open: make(map[streamer]int)}
}

// Close ends every stream, now and later: call it as the server shuts
// down, since a stream never goes idle by itself.
func (h *EventStream) Close() { h.closeOnce.Do(func() { close(h.closed) }) }

// enter counts a stream of c's as open, and returns the function that ends
// it, or false when c has MaxOpen open already.
func (h *EventStream) enter(c streamer) (func(), bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.open[c] >= h.opts.MaxOpen {
		return nil, false
	}
	h.open[c]++
	return func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		if h.open[c]--; h.open[c] == 0 {
			delete(h.open, c)
		}
	}, true
}

// streamRequest is what a request asks of the stream, checked.
type streamRequest struct {
	kinds []string
	from  cursor // the position to follow each customer after
}

// ServeHTTP streams the events r asks for, or answers why not: 401 with
// no caller, 403 for a caller whose roles do not allow the stream or who
// names a customer they may not see, 400 for a request that is not one,
// 429 for a caller with MaxOpen streams open already, 503 when the broker
// keeps no log.
func (h *EventStream) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	id, ok := role.FromContext(r.Context())
	switch {
	case !ok:
		plainError(w, "sign-in required", http.StatusUnauthorized)
		return
	case !role.AllowsSome(id, role.Events):
		plainError(w, "permission denied", http.StatusForbidden)
		return
	case h.opts.Log == nil || h.opts.Customers == nil:
		plainError(w, "not available: this broker keeps no event log", http.StatusServiceUnavailable)
		return
	}
	release, ok := h.enter(streamerOf(id))
	if !ok {
		plainError(w, fmt.Sprintf("you have the most event streams open that you may (%d): end one first",
			h.opts.MaxOpen), http.StatusTooManyRequests)
		return
	}
	defer release()
	req, code, err := h.parse(r)
	switch {
	case code == http.StatusInternalServerError:
		h.log.ErrorContext(r.Context(), "event stream failed", "err", err)
		plainError(w, "internal error", code)
		return
	case err != nil:
		plainError(w, err.Error(), code)
		return
	}
	h.run(w, r, h.apiSource(req))
}

// parse checks r's query and cursor against what the caller may see, and
// returns the stream it asks for, or the status and the reason to refuse
// it with.
func (h *EventStream) parse(r *http.Request) (streamRequest, int, error) {
	q := r.URL.Query()
	for k := range q {
		if k != "kind" && k != "customer" && k != "after" {
			return streamRequest{}, http.StatusBadRequest, fmt.Errorf("unknown parameter %q: "+
				"the stream takes kind, customer and after", k)
		}
	}
	kinds := q["kind"]
	if len(kinds) == 0 {
		kinds = feed.Kinds()
	}
	kinds, err := feed.CheckKinds(kinds)
	if err != nil {
		return streamRequest{}, http.StatusBadRequest, err
	}
	customers, code, err := h.customers(r.Context(), q["customer"])
	if err != nil {
		return streamRequest{}, code, err
	}
	from, code, err := streamStart(r, h.opts.Log, customers)
	if err != nil {
		return streamRequest{}, code, err
	}
	return streamRequest{kinds: kinds, from: from}, 0, nil
}

// customers returns the customers named, or every customer the caller may
// see when none is, refusing any they may not see.
func (h *EventStream) customers(ctx context.Context, named []string) ([]eventlog.CustomerID, int, error) {
	known, err := h.opts.Customers.List(ctx)
	if err != nil {
		return nil, http.StatusInternalServerError, fmt.Errorf("list the customers: %w", err)
	}
	visible := make([]eventlog.CustomerID, 0, len(known))
	id, _ := role.FromContext(ctx)
	for _, c := range known {
		if role.Allows(id.For(string(c.ID)), role.Events) {
			visible = append(visible, c.ID)
		}
	}
	if len(named) == 0 {
		named = make([]string, 0, len(visible))
		for _, c := range visible {
			named = append(named, string(c))
		}
	}
	var out []eventlog.CustomerID
	for _, name := range named {
		c := eventlog.CustomerID(name)
		if !slices.Contains(visible, c) {
			return nil, http.StatusForbidden, fmt.Errorf("customer %q is not one you may see", name)
		}
		if !slices.Contains(out, c) {
			out = append(out, c)
		}
	}
	switch {
	case len(out) == 0:
		return nil, http.StatusForbidden, errors.New("there is no customer you may see")
	case len(out) > maxStreamCustomers:
		return nil, http.StatusBadRequest, fmt.Errorf("the stream would follow %d customers: "+
			"name at most %d with customer=", len(out), maxStreamCustomers)
	}
	return out, 0, nil
}

// streamStart returns the position to follow each customer after: those of the
// cursor in Last-Event-ID, or else in after=, with a customer the cursor
// does not name from the start of its log; with neither, each customer's
// head in log.
func streamStart(r *http.Request, log eventlog.Store, customers []eventlog.CustomerID) (cursor, int, error) {
	raw := r.Header.Get("Last-Event-ID")
	if raw == "" {
		raw = r.URL.Query().Get("after")
	}
	var given cursor
	if raw != "" {
		var err error
		if given, err = parseCursor(raw); err != nil {
			return nil, http.StatusBadRequest, err
		}
		for c := range given {
			if !slices.Contains(customers, c) {
				return nil, http.StatusBadRequest, fmt.Errorf("%w: it names a customer the stream does "+
					"not follow", errCursor)
			}
		}
	}
	from := make(cursor, len(customers))
	for _, c := range customers {
		var after *uint64
		if given != nil {
			pos := given[c]
			after = &pos
		}
		pos, err := feed.Start(r.Context(), log, c, after)
		var refused *feed.Refusal
		switch {
		case errors.As(err, &refused):
			return nil, http.StatusBadRequest, fmt.Errorf("customer %q: %w", c, err)
		case err != nil:
			return nil, http.StatusInternalServerError, err
		}
		from[c] = pos
	}
	return from, 0, nil
}

// maxBatch is how many events a stream reads before it sends what they
// make: those ready at once, so a burst is rendered once where a source
// renders a view.
const maxBatch = 100

// streamed is one event a stream read, with the stream's id after it.
type streamed struct {
	event eventlog.Event
	id    string
}

// streamSource is what one stream follows and sends.
type streamSource struct {
	// from is the position to follow each customer after.
	from cursor
	// follow is one call of feed.Follow or feed.FollowAll for c after pos.
	follow func(ctx context.Context, c eventlog.CustomerID, pos uint64, send feed.Send) (uint64, error)
	// messages returns the server-sent messages to send for events read,
	// in order, or "" for none.
	messages func(ctx context.Context, read []streamed) (string, error)
	// tick, when set, returns messages to send at a heartbeat, before its
	// comment, with id the stream's id then; "" for none.
	tick func(ctx context.Context, id string) (string, error)
}

// apiSource is the event stream's source for req: each event as one
// CloudEvent.
func (h *EventStream) apiSource(req streamRequest) streamSource {
	return streamSource{
		from: req.from,
		follow: func(ctx context.Context, c eventlog.CustomerID, pos uint64, send feed.Send) (uint64, error) {
			return feed.Follow(ctx, h.opts.Log, c, pos, req.kinds, streamLimits, send)
		},
		messages: func(_ context.Context, read []streamed) (string, error) {
			var out strings.Builder
			for _, s := range read {
				b, err := json.Marshal(feed.CloudEventOf(s.event))
				if err != nil {
					return "", fmt.Errorf("encode an event: %w", err)
				}
				out.WriteString("id: " + s.id + "\ndata: " + string(b) + "\n\n")
			}
			return out.String(), nil
		},
	}
}

// life is how long a stream that starts now may go on for id: MaxAge, or
// until their sign-in ends when that is sooner.
func (h *EventStream) life(id role.Identity) time.Duration {
	if in, ok := id.SignIn(); ok && !in.Expires.IsZero() {
		return min(h.opts.MaxAge, in.Expires.Sub(h.opts.now()))
	}
	return h.opts.MaxAge
}

// run sends src's messages to w until the client goes, the store or src
// fails, the stream's life ends (see life) or h closes.
func (h *EventStream) run(w http.ResponseWriter, r *http.Request, src streamSource) {
	rc := http.NewResponseController(w)
	// A stream outlives the server's read and write timeouts, which are
	// for ordinary requests; a write that fails ends it.
	if err := errors.Join(rc.SetReadDeadline(time.Time{}), rc.SetWriteDeadline(time.Time{})); err != nil &&
		!errors.Is(err, http.ErrNotSupported) {
		h.log.WarnContext(r.Context(), "event stream: clear the deadlines", "err", err)
	}
	hdr := w.Header()
	hdr.Set("Content-Type", "text/event-stream")
	hdr.Set("Cache-Control", "no-store")
	hdr.Set("X-Content-Type-Options", "nosniff")
	hdr.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	ctx, cancel := context.WithCancel(r.Context())
	events := make(chan eventlog.Event)
	failed := make(chan error, len(src.from)) // one slot per follower, so none blocks
	var wg sync.WaitGroup
	defer wg.Wait()
	defer cancel() // runs before wg.Wait
	for c, pos := range src.from {
		wg.Go(func() { failed <- followInto(ctx, c, pos, src.follow, events) })
	}

	ticks, stop := h.opts.ticker(h.opts.Heartbeat)
	defer stop()
	id, _ := role.FromContext(r.Context()) // whoever serves the stream checked it
	ended, stopTimer := h.opts.timer(h.life(id))
	defer stopTimer()
	at := maps.Clone(src.from)
	// The first message is the cursor alone, so a client that loses the
	// connection before any event resumes where the stream started.
	if err := write(rc, w, "id: "+at.String()+"\n\n"); err != nil {
		return
	}
	read := func(e eventlog.Event) streamed {
		at[e.Customer] = e.Seq
		return streamed{event: e, id: at.String()}
	}
	for {
		var msg string
		var err error
		select {
		case e := <-events:
			msg, err = src.messages(ctx, drain(events, []streamed{read(e)}, read))
		case <-ticks:
			if src.tick != nil {
				msg, err = src.tick(ctx, at.String())
			}
			msg += ": heartbeat\n\n"
		case err := <-failed:
			if ctx.Err() == nil {
				h.log.ErrorContext(ctx, "event stream failed", "err", err)
			}
			return
		case <-ctx.Done():
			return
		case <-ended:
			return
		case <-h.closed:
			return
		}
		if err != nil {
			h.log.ErrorContext(ctx, "event stream failed", "err", err)
			return
		}
		if msg != "" {
			if err := write(rc, w, msg); err != nil {
				return
			}
		}
	}
}

// drain adds to batch, through read, the events ready on events at once,
// up to maxBatch in all.
func drain(events <-chan eventlog.Event, batch []streamed, read func(eventlog.Event) streamed) []streamed {
	for len(batch) < maxBatch {
		select {
		case e := <-events:
			batch = append(batch, read(e))
		default:
			return batch
		}
	}
	return batch
}

// followInto hands events, in order, what follow reads of c's log after
// pos, until ctx ends or the store fails, and returns why it stopped.
func followInto(ctx context.Context, c eventlog.CustomerID, pos uint64,
	follow func(context.Context, eventlog.CustomerID, uint64, feed.Send) (uint64, error),
	events chan<- eventlog.Event,
) error {
	send := func(ctx context.Context, _ string, e eventlog.Event) error {
		select {
		case events <- e:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	for {
		var err error
		if pos, err = follow(ctx, c, pos, send); err != nil {
			return err
		}
	}
}

// write writes s and flushes it to the client.
func write(rc *http.ResponseController, w http.ResponseWriter, s string) error {
	if _, err := w.Write([]byte(s)); err != nil {
		return err
	}
	return rc.Flush()
}

// plainError answers code with msg as plain text, never cached.
func plainError(w http.ResponseWriter, msg string, code int) {
	w.Header().Set("Cache-Control", "no-store")
	http.Error(w, msg, code)
}
