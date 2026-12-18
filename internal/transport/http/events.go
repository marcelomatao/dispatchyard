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
	// Logger receives why streams failed in the broker. Nil discards it.
	Logger *slog.Logger

	// ticker, when set, makes the heartbeat ticks, for tests.
	ticker func(time.Duration) (<-chan time.Time, func())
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
	case !role.Allows(id, role.Events):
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
	h.stream(w, r, req)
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
	from, code, err := h.start(r, customers)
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
	for _, c := range known {
		visible = append(visible, c.ID)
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

// start returns the position to follow each customer after: those of the
// cursor in Last-Event-ID, or else in after=, with a customer the cursor
// does not name from the start of its log; with neither, each customer's
// head.
func (h *EventStream) start(r *http.Request, customers []eventlog.CustomerID) (cursor, int, error) {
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
		pos, err := feed.Start(r.Context(), h.opts.Log, c, after)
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

// stream sends req's events to w until the client goes, the store fails or
// h closes.
func (h *EventStream) stream(w http.ResponseWriter, r *http.Request, req streamRequest) {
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
	failed := make(chan error, len(req.from)) // one slot per follower, so none blocks
	var wg sync.WaitGroup
	defer wg.Wait()
	defer cancel() // runs before wg.Wait
	for c, pos := range req.from {
		wg.Go(func() { failed <- follow(ctx, h.opts.Log, c, pos, req.kinds, events) })
	}

	ticks, stop := h.opts.ticker(h.opts.Heartbeat)
	defer stop()
	at := maps.Clone(req.from)
	// The first message is the cursor alone, so a client that loses the
	// connection before any event resumes where the stream started.
	if err := write(rc, w, "id: "+at.String()+"\n\n"); err != nil {
		return
	}
	for {
		select {
		case e := <-events:
			at[e.Customer] = e.Seq
			b, err := json.Marshal(feed.CloudEventOf(e))
			if err != nil {
				h.log.ErrorContext(ctx, "event stream: encode an event", "err", err)
				return
			}
			if err := write(rc, w, "id: "+at.String()+"\ndata: "+string(b)+"\n\n"); err != nil {
				return
			}
		case <-ticks:
			if err := write(rc, w, ": heartbeat\n\n"); err != nil {
				return
			}
		case err := <-failed:
			if ctx.Err() == nil {
				h.log.ErrorContext(ctx, "event stream failed", "err", err)
			}
			return
		case <-ctx.Done():
			return
		case <-h.closed:
			return
		}
	}
}

// follow hands events, in order, the events of kinds in c's log after pos,
// until ctx ends or the store fails, and returns why it stopped.
func follow(ctx context.Context, log eventlog.Store, c eventlog.CustomerID, pos uint64, kinds []string,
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
		if pos, err = feed.Follow(ctx, log, c, pos, kinds, streamLimits, send); err != nil {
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
