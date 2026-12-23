package dispatchyard

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// EventKind is a kind of event Subscribe can receive.
type EventKind string

// The kinds of event.
const (
	KindAgent   EventKind = "agent"
	KindBlocker EventKind = "blocker"
	KindAnswer  EventKind = "answer"
	// KindLease is leases requested, queued, granted, started, taken back
	// and released. A broker before version 2 of subscribe refuses it.
	KindLease EventKind = "lease"
)

// Event is one event of the broker's log, as subscribe delivers it.
// Nothing in it is signed: it is the broker's word, so act on an answer
// only through WaitForAnswer, which checks it.
type Event struct {
	SubscriptionID string `json:"subscription_id"`
	// Position is the event's place in the log: pass the last one handled
	// as SubscribeInput.After to resume after it.
	Position uint64          `json:"position"`
	Kind     EventKind       `json:"kind"`
	Type     string          `json:"type"`
	ID       string          `json:"id"`
	Subject  string          `json:"subject,omitempty"`
	Time     string          `json:"time"`
	Actor    string          `json:"actor"`
	Data     json.RawMessage `json:"data,omitempty"`
}

// SubscribeInput says which events Subscribe delivers.
type SubscribeInput struct {
	Kinds []EventKind
	// After is the position to start after, the Position of the last event
	// the agent handled. Nil starts at the end of the log, with the events
	// that come next.
	After *uint64
}

// The subscribe tool's positions travel in _meta (see the broker's
// internal/transport/mcp/subscribe.go): the call's after, and the
// result's position read up to.
const (
	metaAfter    = "dev.dispatchyard/after"
	metaPosition = "dev.dispatchyard/position"
	maxPosition  = 1 << 53
	// maxQueued is how many events may wait to be delivered; a broker
	// sends at most 100 a call.
	maxQueued = 10000
)

// Subscribe calls fn with each event of in.Kinds, in the log's order and
// each once, until ctx ends or fn returns an error, which it returns. It
// calls subscribe again as each call returns, after the position the
// last one read up to; after a dropped connection it reconnects with
// backoff and resumes after the last event delivered. Without in.After,
// events in flight when the first connection drops, before any event
// was delivered, may be missed.
func (c *Client) Subscribe(ctx context.Context, in SubscribeInput, fn func(Event) error) error {
	if len(in.Kinds) == 0 {
		return errors.New("dispatchyard: Subscribe needs at least one kind of event")
	}
	if fn == nil {
		return errors.New("dispatchyard: Subscribe needs a function to call with the events")
	}
	s := &subscription{c: c, kinds: slices.Clone(in.Kinds), fn: fn}
	if in.After != nil {
		s.after, s.hasAfter = *in.After, true
		s.seen, s.hasSeen = *in.After, true
	}
	// A progress token per connection: notifications of a lost connection
	// that are handled late go nowhere, and the new call sends them again.
	tok, q := c.progress.open()
	defer func() { c.progress.close(tok) }()
	for {
		start := c.clock()
		n, err := s.round(ctx, tok, q)
		switch {
		case errors.Is(err, ErrConnectionLost):
			c.progress.close(tok)
			tok, q = c.progress.open()
			if s.hasSeen {
				s.after, s.hasAfter = s.seen, true
			}
		case err != nil:
			return err
		}
		if n == 0 && c.clock().Sub(start) < time.Second {
			if err := c.sleep(ctx, c.backoff.Initial); err != nil {
				return err
			}
		}
	}
}

// subscription is the state of one Subscribe.
type subscription struct {
	c     *Client
	kinds []EventKind
	fn    func(Event) error
	// after is where the next call starts; seen is the position of the
	// last event delivered, or skipped as of another kind.
	after, seen       uint64
	hasAfter, hasSeen bool
}

// round makes one subscribe call, delivering its events as they come,
// and returns how many it delivered.
func (s *subscription) round(ctx context.Context, tok string, q *eventQueue) (int, error) {
	meta := mcp.Meta{"progressToken": tok}
	if s.hasAfter {
		meta[metaAfter] = s.after
	}
	callCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	type outcome struct {
		res *mcp.CallToolResult
		err error
	}
	done := make(chan outcome, 1)
	go func() {
		var out struct {
			SubscriptionID string `json:"subscription_id"`
		}
		res, err := s.c.call(callCtx, "subscribe", map[string]any{"kinds": s.kinds}, meta, false, &out)
		done <- outcome{res, err}
	}()
	n := 0
	for {
		select {
		case <-q.ready:
			if err := s.deliver(q, &n); err != nil {
				cancel()
				<-done
				return n, err
			}
		case o := <-done:
			if err := s.deliver(q, &n); err != nil {
				return n, err
			}
			if o.err != nil {
				return n, o.err
			}
			pos, ok := positionOf(o.res.Meta)
			if !ok || (s.hasAfter && pos < s.after) {
				return n, fmt.Errorf("subscribe: %w: the position read up to is missing or before the last",
					ErrProtocol)
			}
			s.after, s.hasAfter = pos, true
			return n, nil
		}
	}
}

// deliver hands fn the queued events it has not seen, of its kinds.
func (s *subscription) deliver(q *eventQueue, n *int) error {
	events, err := q.take()
	for _, e := range events {
		if s.hasSeen && e.Position <= s.seen {
			continue
		}
		s.seen, s.hasSeen = e.Position, true
		if !slices.Contains(s.kinds, e.Kind) {
			continue
		}
		*n++
		if err := s.fn(e); err != nil {
			return err
		}
	}
	return err
}

// positionOf returns the position in a result's meta.
func positionOf(meta mcp.Meta) (uint64, bool) {
	switch v := meta[metaPosition].(type) {
	case float64:
		if v >= 0 && v <= maxPosition && v == math.Trunc(v) {
			return uint64(v), true
		}
	case json.Number:
		if n, err := strconv.ParseUint(string(v), 10, 64); err == nil && n <= maxPosition {
			return n, true
		}
	}
	return 0, false
}

// progressRouter hands the progress notifications of the client's
// connections to the Subscribe whose token they carry.
type progressRouter struct {
	mu     sync.Mutex
	next   uint64
	queues map[string]*eventQueue
}

func newProgressRouter() *progressRouter {
	return &progressRouter{queues: make(map[string]*eventQueue)}
}

// open returns a new token and the queue its events go to.
func (r *progressRouter) open() (string, *eventQueue) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.next++
	tok := "dispatchyard-subscribe-" + strconv.FormatUint(r.next, 10)
	q := &eventQueue{ready: make(chan struct{}, 1)}
	r.queues[tok] = q
	return tok, q
}

func (r *progressRouter) close(tok string) {
	r.mu.Lock()
	delete(r.queues, tok)
	r.mu.Unlock()
}

// handle is the MCP client's progress notification handler. The SDK
// calls it for one connection's notifications one at a time, in order.
func (r *progressRouter) handle(_ context.Context, req *mcp.ProgressNotificationClientRequest) {
	if req == nil || req.Params == nil {
		return
	}
	tok, ok := req.Params.ProgressToken.(string)
	if !ok {
		return
	}
	r.mu.Lock()
	q := r.queues[tok]
	r.mu.Unlock()
	if q != nil {
		q.push(req.Params)
	}
}

// eventQueue holds the events of one token until Subscribe delivers them.
type eventQueue struct {
	ready chan struct{} // signalled on each push

	mu     sync.Mutex
	events []Event
	err    error
}

func (q *eventQueue) push(p *mcp.ProgressNotificationParams) {
	var e Event
	err := json.Unmarshal([]byte(p.Message), &e)
	q.mu.Lock()
	switch {
	case q.err != nil:
	case err != nil || e.Position > maxPosition || float64(e.Position) != p.Progress:
		q.err = fmt.Errorf("subscribe: %w: an event that does not decode, or whose position is not "+
			"its progress", ErrProtocol)
	case len(q.events) >= maxQueued:
		q.err = fmt.Errorf("subscribe: %w: more than %d events at once", ErrProtocol, maxQueued)
	default:
		q.events = append(q.events, e)
	}
	q.mu.Unlock()
	select {
	case q.ready <- struct{}{}:
	default:
	}
}

// take returns the queued events, and the error that stopped the queue.
func (q *eventQueue) take() ([]Event, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	events := q.events
	q.events = nil
	return events, q.err
}
