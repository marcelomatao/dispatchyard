package dispatchyard

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/marcelomatao/dispatchyard/sdk/go/verify"
)

// fakeBroker is an MCP server standing in for a broker, reached over
// in-memory connections, whose tools the test writes. It can refuse
// connections and drop the open ones.
type fakeBroker struct {
	t      *testing.T
	server *mcp.Server

	mu        sync.Mutex
	conns     []net.Conn // the broker's ends of the open connections
	dials     int
	failDials int // refuse this many more connections
}

func newFakeBroker(t *testing.T) *fakeBroker {
	t.Helper()
	f := &fakeBroker{t: t, server: mcp.NewServer(&mcp.Implementation{Name: "fake-broker", Version: "test"}, nil)}
	t.Cleanup(f.dropAll)
	return f
}

// handle serves tool with h; h's result is sent as the structured result.
func (f *fakeBroker) handle(tool string, h func(ctx context.Context, req *mcp.CallToolRequest) (any, error)) {
	f.server.AddTool(&mcp.Tool{Name: tool, InputSchema: map[string]any{"type": "object"}},
		func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			out, err := h(ctx, req)
			if err != nil {
				return nil, err
			}
			if r, ok := out.(*mcp.CallToolResult); ok {
				return r, nil
			}
			return &mcp.CallToolResult{StructuredContent: out}, nil
		})
}

func (f *fakeBroker) endpoint() Endpoint {
	return TransportEndpoint("the fake broker", func() (mcp.Transport, error) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.dials++
		if f.failDials > 0 {
			f.failDials--
			return nil, errors.New("connection refused")
		}
		agentEnd, brokerEnd := net.Pipe()
		st := &mcp.IOTransport{Reader: brokerEnd, Writer: brokerEnd}
		if _, err := f.server.Connect(context.Background(), st, nil); err != nil {
			return nil, err
		}
		f.conns = append(f.conns, brokerEnd)
		return &mcp.IOTransport{Reader: agentEnd, Writer: agentEnd}, nil
	})
}

// dropAll cuts every connection open to the broker, as a network failure
// does.
func (f *fakeBroker) dropAll() {
	f.mu.Lock()
	conns := f.conns
	f.conns = nil
	f.mu.Unlock()
	for _, c := range conns {
		_ = c.Close()
	}
}

func (f *fakeBroker) dialCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.dials
}

// args decodes a call's arguments.
func args[T any](t *testing.T, req *mcp.CallToolRequest) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(req.Params.Arguments, &v); err != nil {
		t.Errorf("arguments %s: %v", req.Params.Arguments, err)
	}
	return v
}

// connectFake connects a client to f, trusting the fixtures' test key, with
// a clock at now and backoff waits recorded instead of slept.
func connectFake(t *testing.T, f *fakeBroker, now time.Time) (*Client, *[]time.Duration) {
	t.Helper()
	c, err := Connect(t.Context(), Options{
		Endpoint: f.endpoint(), TrustedKeys: []verify.Key{testKey(t)}, Clock: func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	waits := &[]time.Duration{}
	c.sleep = func(ctx context.Context, d time.Duration) error {
		mu.Lock()
		*waits = append(*waits, d)
		mu.Unlock()
		return ctx.Err()
	}
	t.Cleanup(func() { _ = c.Close() })
	return c, waits
}
