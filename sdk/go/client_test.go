package dispatchyard

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"go.uber.org/goleak"

	"github.com/marcelomatao/dispatchyard/sdk/go/verify"
)

func TestMain(m *testing.M) { goleak.VerifyTestMain(m) }

var testNow = time.Date(2026, 12, 18, 10, 1, 0, 0, time.UTC)

func TestConnectNeedsAnEndpointAndAKey(t *testing.T) {
	f := newFakeBroker(t)
	if _, err := Connect(t.Context(), Options{TrustedKeys: []verify.Key{testKey(t)}}); err == nil {
		t.Error("Connect with no endpoint did not fail")
	}
	if _, err := Connect(t.Context(), Options{Endpoint: f.endpoint()}); err == nil {
		t.Error("Connect with no trusted key did not fail")
	}
	bad := testKey(t)
	bad.ID = "ak_000000000000000000000000"
	if _, err := Connect(t.Context(), Options{Endpoint: f.endpoint(), TrustedKeys: []verify.Key{bad}}); !errors.Is(err, verify.ErrBadKey) {
		t.Errorf("Connect with a key under another id: %v, want ErrBadKey", err)
	}
	if f.dialCount() != 0 {
		t.Errorf("Connect dialled %d times before refusing its options", f.dialCount())
	}
}

func TestRegisterAndHeartbeat(t *testing.T) {
	f := newFakeBroker(t)
	staleAt := testNow.Add(time.Minute)
	f.handle("register", func(_ context.Context, req *mcp.CallToolRequest) (any, error) {
		if in := args[RegisterInput](t, req); in.Label != "builder" {
			t.Errorf("register got %+v", in)
		}
		return map[string]any{"session_id": "s1", "heartbeat_seconds": 20, "stale_at": staleAt}, nil
	})
	f.handle("heartbeat", func(_ context.Context, req *mcp.CallToolRequest) (any, error) {
		if in := args[HeartbeatInput](t, req); in != (HeartbeatInput{SessionID: "s1", Doing: "tests"}) {
			t.Errorf("heartbeat got %+v", in)
		}
		return map[string]any{"session_id": "s1", "stale_at": staleAt}, nil
	})
	c := connectFake(t, f, testNow)
	s, err := c.Register(t.Context(), RegisterInput{Label: "builder"})
	if err != nil || s != (Session{ID: "s1", HeartbeatSeconds: 20, StaleAt: staleAt}) {
		t.Fatalf("Register = %+v, %v", s, err)
	}
	hb, err := c.Heartbeat(t.Context(), HeartbeatInput{SessionID: "s1", Doing: "tests"})
	if err != nil || hb != (HeartbeatResult{SessionID: "s1", StaleAt: staleAt}) {
		t.Fatalf("Heartbeat = %+v, %v", hb, err)
	}
}

// A refusal by the broker is a *ToolError, and is not retried.
func TestToolErrorIsReturned(t *testing.T) {
	f := newFakeBroker(t)
	var calls atomic.Int32
	f.handle("heartbeat", func(context.Context, *mcp.CallToolRequest) (any, error) {
		calls.Add(1)
		return nil, errors.New("no such session")
	})
	c := connectFake(t, f, testNow)
	_, err := c.Heartbeat(t.Context(), HeartbeatInput{SessionID: "nope"})
	var te *ToolError
	if !errors.As(err, &te) || te.Tool != "heartbeat" || te.Message != "no such session" || calls.Load() != 1 {
		t.Errorf("Heartbeat = %v (%d calls), want the broker's refusal once", err, calls.Load())
	}
}

// A result not in the schema's form is ErrProtocol.
func TestMalformedResult(t *testing.T) {
	f := newFakeBroker(t)
	f.handle("register", func(context.Context, *mcp.CallToolRequest) (any, error) {
		return map[string]any{"session_id": 7}, nil
	})
	c := connectFake(t, f, testNow)
	if _, err := c.Register(t.Context(), RegisterInput{}); !errors.Is(err, ErrProtocol) {
		t.Errorf("Register = %v, want ErrProtocol", err)
	}
}

func TestClosedClient(t *testing.T) {
	c := connectFake(t, newFakeBroker(t), testNow)
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Heartbeat(t.Context(), HeartbeatInput{SessionID: "s1"}); !errors.Is(err, ErrClosed) {
		t.Errorf("Heartbeat after Close: %v, want ErrClosed", err)
	}
}
