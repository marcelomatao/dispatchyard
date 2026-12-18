package httptransport

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"

	"github.com/marcelomatao/dispatchyard/internal/customer"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/feed"
	"github.com/marcelomatao/dispatchyard/internal/identity/role"
)

// EventsPath is where the event stream is served.
const EventsPath = "/events/v1"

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
	// Logger receives why streams failed in the broker. Nil discards it.
	Logger *slog.Logger
}

// EventStream serves the event stream: the events of the kinds and customers a
// caller asks for, as server-sent events whose data is one CloudEvent
// each (see feed.CloudEventOf) and whose id is the stream's cursor.
type EventStream struct {
	opts EventsOptions
	log  *slog.Logger
}

// NewEventsHandler returns the event stream's handler. It serves a caller
// the request's context names (see role.NewContext) whose roles allow
// role.Events; whoever serves it checks who that is first.
func NewEventsHandler(opts EventsOptions) *EventStream {
	log := opts.Logger
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return &EventStream{opts: opts, log: log}
}

// streamRequest is what a request asks of the stream, checked.
type streamRequest struct {
	kinds []string
	from  cursor // the position to follow each customer after
}

// ServeHTTP streams the events r asks for, or answers why not: 401 with
// no caller, 403 for a caller whose roles do not allow the stream or who
// names a customer they may not see, 400 for a request that is not one,
// 503 when the broker keeps no log.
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
		if k != "kind" && k != "customer" {
			return streamRequest{}, http.StatusBadRequest, fmt.Errorf("unknown parameter %q: "+
				"the stream takes kind and customer", k)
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
	from, err := h.start(r.Context(), customers)
	if err != nil {
		return streamRequest{}, http.StatusInternalServerError, err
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

// start returns the position to follow each customer after: its head.
func (h *EventStream) start(ctx context.Context, customers []eventlog.CustomerID) (cursor, error) {
	from := make(cursor, len(customers))
	for _, c := range customers {
		pos, err := feed.Start(ctx, h.opts.Log, c, nil)
		if err != nil {
			return nil, err
		}
		from[c] = pos
	}
	return from, nil
}

// stream starts the stream req asks for on w.
func (h *EventStream) stream(w http.ResponseWriter, _ *http.Request, req streamRequest) {
	rc := http.NewResponseController(w)
	hdr := w.Header()
	hdr.Set("Content-Type", "text/event-stream")
	hdr.Set("Cache-Control", "no-store")
	hdr.Set("X-Content-Type-Options", "nosniff")
	hdr.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	// The first message is the cursor alone, so a client that loses the
	// connection before any event resumes where the stream started.
	// The status is sent; a failed write has no one to be reported to.
	_ = write(rc, w, "id: "+req.from.String()+"\n\n")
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
