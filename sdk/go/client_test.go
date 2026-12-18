package dispatchyard

import (
	"context"
	"errors"
	"os"
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"go.uber.org/goleak"

	"github.com/marcelomatao/dispatchyard/sdk/go/verify"
)

func TestMain(m *testing.M) {
	if os.Getenv(stdioBrokerEnv) == "1" {
		os.Exit(serveStdioBroker())
	}
	goleak.VerifyTestMain(m)
}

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
	c, _ := connectFake(t, f, testNow)
	s, err := c.Register(t.Context(), RegisterInput{Label: "builder"})
	if err != nil || s != (Session{ID: "s1", HeartbeatSeconds: 20, StaleAt: staleAt}) {
		t.Fatalf("Register = %+v, %v", s, err)
	}
	hb, err := c.Heartbeat(t.Context(), HeartbeatInput{SessionID: "s1", Doing: "tests"})
	if err != nil || hb != (HeartbeatResult{SessionID: "s1", StaleAt: staleAt}) {
		t.Fatalf("Heartbeat = %+v, %v", hb, err)
	}
}

// A manager agent's answer goes to the broker as given.
func TestAnswer(t *testing.T) {
	f := newFakeBroker(t)
	f.handle("answer", func(_ context.Context, req *mcp.CallToolRequest) (any, error) {
		want := AnswerInput{BlockerID: "blk_1", Option: "yes", Reason: "the tests pass"}
		if in := args[AnswerInput](t, req); in != want {
			t.Errorf("answer got %+v, want %+v", in, want)
		}
		return map[string]any{"blocker_id": "blk_1", "accepted": true}, nil
	})
	c, _ := connectFake(t, f, testNow)
	res, err := c.Answer(t.Context(), AnswerInput{BlockerID: "blk_1", Option: "yes", Reason: "the tests pass"})
	if err != nil || res != (AnswerResult{BlockerID: "blk_1", Accepted: true}) {
		t.Errorf("Answer = %+v, %v", res, err)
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
	c, _ := connectFake(t, f, testNow)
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
	c, _ := connectFake(t, f, testNow)
	if _, err := c.Register(t.Context(), RegisterInput{}); !errors.Is(err, ErrProtocol) {
		t.Errorf("Register = %v, want ErrProtocol", err)
	}
}

// After a dropped connection, a call that is safe to repeat is made again
// on a new connection, after backing off from refused ones; one that is
// not returns ErrConnectionLost, and the next call reconnects.
func TestReconnectAfterADrop(t *testing.T) {
	f := newFakeBroker(t)
	var beats atomic.Int32
	f.handle("heartbeat", func(ctx context.Context, _ *mcp.CallToolRequest) (any, error) {
		if beats.Add(1) == 1 {
			go f.dropAll()
			<-ctx.Done() // the drop ends this call
			return nil, ctx.Err()
		}
		return map[string]any{"session_id": "s1", "stale_at": testNow}, nil
	})
	var registers atomic.Int32
	f.handle("register", func(ctx context.Context, _ *mcp.CallToolRequest) (any, error) {
		if registers.Add(1) == 1 {
			go f.dropAll()
			<-ctx.Done()
			return nil, ctx.Err()
		}
		return map[string]any{"session_id": "s2", "heartbeat_seconds": 20, "stale_at": testNow}, nil
	})
	c, waits := connectFake(t, f, testNow)
	f.mu.Lock()
	f.failDials = 3
	f.mu.Unlock()
	if _, err := c.Heartbeat(t.Context(), HeartbeatInput{SessionID: "s1"}); err != nil {
		t.Fatalf("Heartbeat across a drop: %v", err)
	}
	if want := []time.Duration{100 * time.Millisecond, 200 * time.Millisecond, 400 * time.Millisecond}; !equal(*waits, want) {
		t.Errorf("backed off %v, want %v", *waits, want)
	}
	if beats.Load() != 2 || f.dialCount() != 5 {
		t.Errorf("%d heartbeats over %d dials, want 2 over 5", beats.Load(), f.dialCount())
	}
	if _, err := c.Register(t.Context(), RegisterInput{}); !errors.Is(err, ErrConnectionLost) {
		t.Errorf("Register across a drop: %v, want ErrConnectionLost", err)
	}
	if registers.Load() != 1 {
		t.Errorf("register was called %d times across the drop, want once", registers.Load())
	}
	if s, err := c.Register(t.Context(), RegisterInput{}); err != nil || s.ID != "s2" {
		t.Errorf("Register after the drop: %+v, %v", s, err)
	}
}

func TestClosedClient(t *testing.T) {
	c, _ := connectFake(t, newFakeBroker(t), testNow)
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Heartbeat(t.Context(), HeartbeatInput{SessionID: "s1"}); !errors.Is(err, ErrClosed) {
		t.Errorf("Heartbeat after Close: %v, want ErrClosed", err)
	}
}

func equal(a, b []time.Duration) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// Close stops a reconnect that is backing off, at once.
func TestCloseStopsAReconnect(t *testing.T) {
	f := newFakeBroker(t)
	f.handle("heartbeat", func(context.Context, *mcp.CallToolRequest) (any, error) {
		return map[string]any{"session_id": "s1", "stale_at": testNow}, nil
	})
	c, _ := connectFake(t, f, testNow)
	c.sleep = c.sleepCtx
	f.mu.Lock()
	f.failDials = 1 << 30
	f.mu.Unlock()
	f.dropAll()
	errc := make(chan error, 1)
	go func() {
		_, err := c.Heartbeat(t.Context(), HeartbeatInput{SessionID: "s1"})
		errc <- err
	}()
	for f.dialCount() < 3 {
		runtime.Gosched()
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	if err := <-errc; !errors.Is(err, ErrClosed) {
		t.Errorf("Heartbeat while closing: %v, want ErrClosed", err)
	}
}
