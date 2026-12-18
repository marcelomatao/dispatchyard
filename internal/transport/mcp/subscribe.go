package mcptransport

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
)

// The subscribe tool, as version 1 of its schema allows it to work.
//
// The schema's input names only the kinds, and its result only the
// subscription's id, with events arriving "as notifications". So a call
// is a long poll whose events arrive as MCP progress notifications on
// the call's own progress token, which a client must send
// (_meta.progressToken): each notification's progress is the event's
// position in its customer's log (its sequence number) and its message
// is the event as JSON (see delivered). Progress notifications travel on
// the call's own stream, in order, before its result, on stdio and
// streamable HTTP alike, and MCP SDKs hand them to a progress callback.
// The other notifications a server may send after a call has returned
// need the client to opt in (logging) or a newer protocol version
// (resource subscriptions), and are lost when no stream is open.
//
// The call delivers the events of its kinds after a position, waits up
// to subscribeLimits.wait for one when there are none yet, and returns
// once it has delivered some or the wait ran out. Its result carries, in
// _meta["dev.dispatchyard/position"], the position up to which it read:
// past the last event delivered, and past events of other kinds. The
// next call resumes there by sending it as
// _meta["dev.dispatchyard/after"]; a call without it starts at the
// customer's head. After a lost connection, an agent resumes after the
// position of the last event it received, or of the last result: the
// stream is ordered, so the events it received are all those before it,
// and none is lost or sent twice. A client that handles notifications
// after the result may see one twice across calls, and should drop an
// event whose position it has seen.
//
// Version 1 of the schema has no field for either position, so they go
// in _meta; a version 2 should make them an input and an output field.
const (
	metaAfter    = "dev.dispatchyard/after"
	metaPosition = "dev.dispatchyard/position"
)

// maxPosition is the largest position a JSON number carries exactly.
const maxPosition = 1 << 53

type subscribeIn struct {
	Kinds []string `json:"kinds"`
}

type subscribeOut struct {
	SubscriptionID string `json:"subscription_id"`
}

var errNoProgressToken = errors.New("subscribe sends its events as progress notifications: " +
	"call it with a progress token in _meta.progressToken")

// subscribe serves the subscribe tool for the calling agent, within its
// customer.
func (ts *tools) subscribe() mcp.ToolHandlerFor[subscribeIn, subscribeOut] {
	if ts.subs == nil {
		return refuseAll[subscribeIn, subscribeOut](noLog("subscribe"))
	}
	return func(ctx context.Context, req *mcp.CallToolRequest, in subscribeIn) (*mcp.CallToolResult, subscribeOut, error) {
		c, ok := CallerOf(req)
		if !ok {
			return nil, subscribeOut{}, errNoCaller
		}
		if req.Params == nil || req.Params.GetProgressToken() == nil {
			return nil, subscribeOut{}, errNoProgressToken
		}
		sub := subscription{id: "sub_" + rand.Text(), caller: c, kinds: in.Kinds}
		if after, ok, err := afterOf(req.Params.Meta); err != nil {
			return nil, subscribeOut{}, err
		} else if ok {
			sub.after = &after
		}
		token := req.Params.GetProgressToken()
		pos, err := ts.subs.run(ctx, sub, func(ctx context.Context, d delivered) error {
			b, err := json.Marshal(d)
			if err != nil {
				return fmt.Errorf("encode event %d: %w", d.Position, err)
			}
			return req.Session.NotifyProgress(ctx, &mcp.ProgressNotificationParams{
				ProgressToken: token, Progress: float64(d.Position), Message: string(b),
			})
		})
		switch {
		case err == nil:
		case errors.Is(err, errSubscription) || ctx.Err() != nil:
			return nil, subscribeOut{}, err
		default:
			return nil, subscribeOut{}, ts.failed(ctx, "subscribe", err)
		}
		return &mcp.CallToolResult{Meta: mcp.Meta{metaPosition: pos}}, subscribeOut{SubscriptionID: sub.id}, nil
	}
}

// afterOf returns the position in meta to resume after, and false when
// there is none.
func afterOf(meta mcp.Meta) (uint64, bool, error) {
	v, ok := meta[metaAfter]
	if !ok || v == nil {
		return 0, false, nil
	}
	var n uint64
	var err error
	switch v := v.(type) {
	case float64:
		if v >= 0 && v <= maxPosition && v == math.Trunc(v) {
			n = uint64(v)
		} else {
			err = errSubscription
		}
	case json.Number:
		n, err = strconv.ParseUint(string(v), 10, 64)
	case string:
		n, err = strconv.ParseUint(v, 10, 64)
	default:
		err = errSubscription
	}
	if err != nil || n > maxPosition {
		return 0, false, refusef("_meta %s must be a whole number from 0 to 2^53, the position of "+
			"the last event received", metaAfter)
	}
	return n, true, nil
}

// subscribeLimits bound one subscribe call, and the calls of one agent.
type subscribeLimits struct {
	// page is how many events one read of the log returns at most.
	page int
	// maxEvents is how many events one call delivers at most, and maxScan
	// how many it reads, delivered or not.
	maxEvents, maxScan int
	// maxOpen is how many subscribe calls one agent may have open at once.
	maxOpen int
	// wait is how long a call that has caught up waits for a new event.
	wait time.Duration
}

// defaultSubscribeLimits are the limits of the broker's subscribe tool.
// The wait stays under the 30 seconds after which proxies and clients
// commonly give up on a quiet request.
var defaultSubscribeLimits = subscribeLimits{
	page: 100, maxEvents: 100, maxScan: 1000, maxOpen: 8, wait: 25 * time.Second,
}

// subscribeLimitsOf returns the subscribe tool's limits on a broker with
// opts.
func subscribeLimitsOf(opts ServerOptions) subscribeLimits {
	limits := defaultSubscribeLimits
	if opts.SubscribeWait > 0 {
		limits.wait = opts.SubscribeWait
	}
	return limits
}

// errSubscription marks a subscribe call the broker refuses for what it
// asked; its message is for the agent.
var errSubscription = errors.New("subscribe")

func refusef(format string, args ...any) error {
	return fmt.Errorf("%w: %s", errSubscription, fmt.Sprintf(format, args...))
}

// subscription is one subscribe call.
type subscription struct {
	id     string
	caller Caller
	kinds  []string
	// after is the position to deliver the events after, or nil for the
	// customer's head when the call starts.
	after *uint64
}

// subscriber serves subscribe calls from a log: each call reads its
// caller's customer's log, and only that, after a position.
type subscriber struct {
	log    eventlog.Store
	limits subscribeLimits

	mu   sync.Mutex
	open map[Caller]int // the calls open per agent
}

func newSubscriber(log eventlog.Store, limits subscribeLimits) *subscriber {
	return &subscriber{log: log, limits: limits, open: make(map[Caller]int)}
}

// run delivers to send, in order, the events of sub's customer of sub's
// kinds after sub's position, and returns the position up to which it
// read: the one to resume after. It returns once it has delivered what
// was there, or after waiting up to its limit for a new event, or at
// its limits of events delivered or read. A refusal matches
// errSubscription; any other error is the broker's, or send's.
func (s *subscriber) run(ctx context.Context, sub subscription, send func(context.Context, delivered) error) (uint64, error) {
	kinds, err := checkKinds(sub.kinds)
	if err != nil {
		return 0, err
	}
	release, err := s.enter(sub.caller)
	if err != nil {
		return 0, err
	}
	defer release()
	// The customer is the checked caller's, and every read below names it,
	// so the store itself keeps the call to its log (on Postgres, under
	// row-level security too).
	customer := sub.caller.Customer
	head, err := s.log.Head(ctx, customer)
	if err != nil {
		return 0, fmt.Errorf("subscribe: head of %s: %w", customer, err)
	}
	pos := head.Seq
	if sub.after != nil {
		if *sub.after > head.Seq {
			return 0, refusef("position %d is past the end of this customer's log, at %d", *sub.after, head.Seq)
		}
		pos = *sub.after
	}
	waitCtx, cancel := context.WithTimeout(ctx, s.limits.wait)
	defer cancel()
	sent, read := 0, 0
	for {
		events, err := s.log.Read(ctx, customer, pos+1, s.limits.page)
		if err != nil {
			return pos, fmt.Errorf("subscribe: read %s after %d: %w", customer, pos, err)
		}
		for _, e := range events {
			if e.Customer != customer || e.Seq != pos+1 {
				return pos, fmt.Errorf("subscribe: the store answered a read of %s after %d with seq %d of %s",
					customer, pos, e.Seq, e.Customer)
			}
			pos, read = e.Seq, read+1
			if kind := kindOf(e.Type); slices.Contains(kinds, kind) {
				if err := send(ctx, deliveredOf(sub.id, kind, e)); err != nil {
					return pos, err
				}
				sent++
			}
			if sent >= s.limits.maxEvents || read >= s.limits.maxScan {
				return pos, nil
			}
		}
		if len(events) == s.limits.page {
			continue
		}
		if sent > 0 {
			return pos, nil
		}
		switch err := s.log.Wait(waitCtx, customer, pos); {
		case ctx.Err() != nil:
			return pos, ctx.Err()
		case errors.Is(err, context.DeadlineExceeded):
			return pos, nil
		case err != nil:
			return pos, fmt.Errorf("subscribe: wait on %s after %d: %w", customer, pos, err)
		}
	}
}

// checkKinds returns kinds checked to be one to three of the kinds the
// schema allows, without repeats.
func checkKinds(kinds []string) ([]string, error) {
	if len(kinds) == 0 {
		return nil, refusef("no kinds: name at least one of agent, blocker, answer")
	}
	if len(kinds) > len(kindPrefixes) {
		return nil, refusef("%d kinds: name at most %d", len(kinds), len(kindPrefixes))
	}
	out := make([]string, 0, len(kinds))
	for _, k := range kinds {
		if !slices.ContainsFunc(kindPrefixes, func(p struct{ kind, prefix string }) bool { return p.kind == k }) {
			// Checked against the schema already, so it is safe to echo.
			return nil, refusef("unknown kind %q: name agent, blocker or answer", k)
		}
		if !slices.Contains(out, k) {
			out = append(out, k)
		}
	}
	return out, nil
}

// enter counts a call of c's as open, and returns the function that ends
// it; it refuses the call when c has maxOpen open already.
func (s *subscriber) enter(c Caller) (func(), error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.open[c] >= s.limits.maxOpen {
		return nil, refusef("this agent has the most subscribe calls open that it may (%d): "+
			"end one first", s.limits.maxOpen)
	}
	s.open[c]++
	return func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.open[c]--; s.open[c] == 0 {
			delete(s.open, c)
		}
	}, nil
}
