package mcptransport

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/marcelomatao/dispatchyard/internal/agentsession"
	"github.com/marcelomatao/dispatchyard/internal/blocker"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/store/memory"
)

// callerOn returns a receiving middleware that hands every call the
// checked caller, as the HTTP transports do (see withCaller).
func callerOn(t *testing.T, c Caller) mcp.Middleware {
	t.Helper()
	b, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	return func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			if call, ok := req.(*mcp.CallToolRequest); ok {
				call.Extra = &mcp.RequestExtra{Header: http.Header{callerHeader: {string(b)}}}
			}
			return next(ctx, method, req)
		}
	}
}

// subscribeClient is a client session on a broker that records to store,
// called as caller (as no one when nil), with the progress notifications
// it receives.
type subscribeClient struct {
	cs       *mcp.ClientSession
	progress chan *mcp.ProgressNotificationParams
}

func connectSubscriber(t *testing.T, store eventlog.Store, caller *Caller) *subscribeClient {
	t.Helper()
	return connectSubscriberWith(t, ServerOptions{Version: "test", Log: store}, caller)
}

func connectSubscriberWith(t *testing.T, opts ServerOptions, caller *Caller) *subscribeClient {
	t.Helper()
	srv, err := NewServer(opts)
	if err != nil {
		t.Fatal(err)
	}
	if caller != nil {
		srv.AddReceivingMiddleware(callerOn(t, *caller))
	}
	st, ct := mcp.NewInMemoryTransports()
	ss, err := srv.Connect(t.Context(), st, nil)
	if err != nil {
		t.Fatal(err)
	}
	c := &subscribeClient{progress: make(chan *mcp.ProgressNotificationParams, 100)}
	c.cs, err = mcp.NewClient(&mcp.Implementation{Name: "test-agent", Version: "test"}, &mcp.ClientOptions{
		ProgressNotificationHandler: func(_ context.Context, req *mcp.ProgressNotificationClientRequest) {
			c.progress <- req.Params
		},
	}).Connect(t.Context(), ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = c.cs.Close()
		_ = ss.Wait()
	})
	return c
}

// subscribe calls the subscribe tool with meta as the call's _meta.
func (c *subscribeClient) subscribe(t *testing.T, meta mcp.Meta, kinds ...string) *mcp.CallToolResult {
	t.Helper()
	res, err := c.cs.CallTool(t.Context(), &mcp.CallToolParams{
		Meta: meta, Name: "subscribe", Arguments: map[string]any{"kinds": kinds},
	})
	if err != nil {
		t.Fatalf("CallTool: %v", err)
	}
	return res
}

// next returns the next progress notification the client received.
func (c *subscribeClient) next(t *testing.T) *mcp.ProgressNotificationParams {
	t.Helper()
	select {
	case p := <-c.progress:
		return p
	case <-t.Context().Done():
		t.Fatal("no progress notification came")
		return nil
	}
}

// A subscribe call sends each event of the caller's customer of its kinds
// as a progress notification on the call's token, with the event's
// position as the progress and the event as JSON in the message, and
// returns the subscription's id and the position to resume after.
func TestSubscribeToolSendsEventsAsProgressNotifications(t *testing.T) {
	store := memory.New()
	appendTo(t, store, "acme", agentsession.TypeRegistered, "dev.dispatchyard.sealing.key_destroyed", blocker.RaisedType)
	appendTo(t, store, "globex", agentsession.TypeRegistered, blocker.RaisedType, blocker.RaisedType, blocker.RaisedType)
	c := connectSubscriber(t, store, &buildBot)
	res := c.subscribe(t, mcp.Meta{"progressToken": "tok-1", metaAfter: 0}, "agent", "blocker")
	if res.IsError {
		t.Fatalf("subscribe: %s", text(res))
	}
	var out subscribeOut
	b, err := json.Marshal(res.StructuredContent)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &out); err != nil || !strings.HasPrefix(out.SubscriptionID, "sub_") {
		t.Fatalf("structured content %s: %v", b, err)
	}
	if res.Meta[metaPosition] != float64(3) {
		t.Errorf("_meta = %v, want the position 3", res.Meta)
	}
	var got []uint64
	for range 2 {
		p := c.next(t)
		var d delivered
		if err := json.Unmarshal([]byte(p.Message), &d); err != nil {
			t.Fatalf("message %q: %v", p.Message, err)
		}
		if p.ProgressToken != "tok-1" || p.Progress != float64(d.Position) ||
			d.SubscriptionID != out.SubscriptionID || !strings.HasSuffix(d.ID, "-acme") {
			t.Errorf("notification %+v carries %+v", p, d)
		}
		got = append(got, d.Position)
	}
	if !slices.Equal(got, []uint64{1, 3}) {
		t.Errorf("notified positions %v, want acme's 1 and 3", got)
	}
	select {
	case p := <-c.progress:
		t.Errorf("an extra notification: %+v", p)
	default:
	}
}

// The position to resume after may be a whole number or a decimal string.
func TestSubscribeToolTakesThePositionAsANumberOrAString(t *testing.T) {
	store := memory.New()
	appendTo(t, store, "acme", agentsession.TypeRegistered, agentsession.TypeHeartbeat, agentsession.TypeStale)
	c := connectSubscriber(t, store, &buildBot)
	for _, after := range []any{2, "2"} {
		res := c.subscribe(t, mcp.Meta{"progressToken": 7, metaAfter: after}, "agent")
		if res.IsError || res.Meta[metaPosition] != float64(3) {
			t.Fatalf("after %#v: %s, _meta %v", after, text(res), res.Meta)
		}
		if p := c.next(t); p.Progress != 3 {
			t.Errorf("after %#v: notified %v, want only the event at 3", after, p.Progress)
		}
	}
}

// A call with no position starts at the head; when nothing comes within
// the broker's wait, it returns with no event and the head as the
// position to resume after.
func TestSubscribeToolStartsAtTheHeadAndWaitsAsConfigured(t *testing.T) {
	store := memory.New()
	appendTo(t, store, "acme", agentsession.TypeRegistered, agentsession.TypeHeartbeat)
	c := connectSubscriberWith(t, ServerOptions{Version: "test", Log: store, SubscribeWait: time.Millisecond}, &buildBot)
	res := c.subscribe(t, mcp.Meta{"progressToken": "t"}, "agent")
	if res.IsError || res.Meta[metaPosition] != float64(2) {
		t.Errorf("subscribe: %s, _meta %v; want no error and the head, 2", text(res), res.Meta)
	}
}

// Calls the tool cannot serve are tool errors that say why, and send no
// notification.
func TestSubscribeToolRefuses(t *testing.T) {
	store := memory.New()
	appendTo(t, store, "acme", agentsession.TypeRegistered)
	for name, c := range map[string]struct {
		caller *Caller
		meta   mcp.Meta
		want   string
	}{
		"no caller":         {nil, mcp.Meta{"progressToken": "t"}, "cannot tell who is calling"},
		"no progress token": {&buildBot, mcp.Meta{metaAfter: 0}, "progress token"},
		"a negative position": {&buildBot, mcp.Meta{"progressToken": "t", metaAfter: -1},
			metaAfter + " must be"},
		"a fraction":    {&buildBot, mcp.Meta{"progressToken": "t", metaAfter: 0.5}, metaAfter + " must be"},
		"a huge number": {&buildBot, mcp.Meta{"progressToken": "t", metaAfter: 1e300}, metaAfter + " must be"},
		"not a number":  {&buildBot, mcp.Meta{"progressToken": "t", metaAfter: "two"}, metaAfter + " must be"},
		"an object":     {&buildBot, mcp.Meta{"progressToken": "t", metaAfter: map[string]any{}}, metaAfter + " must be"},
		"past the log":  {&buildBot, mcp.Meta{"progressToken": "t", metaAfter: 2}, "past the end"},
		"past for globex": {&Caller{Customer: "globex", Agent: "globex-bot"},
			mcp.Meta{"progressToken": "t", metaAfter: 1}, "past the end of this customer's log, at 0"},
	} {
		t.Run(name, func(t *testing.T) {
			cl := connectSubscriber(t, store, c.caller)
			res := cl.subscribe(t, c.meta, "agent")
			if !res.IsError || !strings.Contains(text(res), c.want) {
				t.Errorf("result %v: %q, want a tool error that says %q", res.IsError, text(res), c.want)
			}
			select {
			case p := <-cl.progress:
				t.Errorf("a refused call notified %+v", p)
			default:
			}
		})
	}
}
