//go:build integration

package server

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/marcelomatao/dispatchyard/internal/agentsession"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/store/memory"
	mcptransport "github.com/marcelomatao/dispatchyard/internal/transport/mcp"
)

// fakeClock is a clock that moves only when the test moves it.
type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// registerOver calls register on cs and returns the new session's id.
func registerOver(t *testing.T, cs *mcp.ClientSession) string {
	t.Helper()
	res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "register", Arguments: map[string]any{}})
	if err != nil {
		t.Fatal(err)
	}
	if res.IsError {
		t.Fatalf("register: %+v", res.Content)
	}
	b, err := json.Marshal(res.StructuredContent)
	if err != nil {
		t.Fatal(err)
	}
	var out struct {
		SessionID string `json:"session_id"`
	}
	if err := json.Unmarshal(b, &out); err != nil || out.SessionID == "" {
		t.Fatalf("register's result %s: %v", b, err)
	}
	return out.SessionID
}

// waitForEvent waits for customer c's event at seq and returns it.
func waitForEvent(t *testing.T, store eventlog.Store, c eventlog.CustomerID, seq uint64) eventlog.Event {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	if err := store.Wait(ctx, c, seq-1); err != nil {
		t.Fatalf("no event %d in %s's log: %v", seq, c, err)
	}
	events, err := store.Read(t.Context(), c, seq, 1)
	if err != nil || len(events) != 1 {
		t.Fatalf("read event %d of %s: %v", seq, c, err)
	}
	return events[0]
}

// A local-mode server records an agent's session in the log it was given,
// and its sweeper marks the session stale once the agent stops; the sweeper
// stops with the server.
func TestIntegrationLocalServerRecordsSessionsAndMarksThemStale(t *testing.T) {
	store := memory.New()
	clock := &fakeClock{now: time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)}
	ticks := make(chan time.Time)
	sock := filepath.Join(t.TempDir(), "run", "mcp.sock")
	ctx, cancel := context.WithCancel(t.Context())
	ready, result := make(chan Addrs, 1), make(chan error, 1)
	go func() {
		result <- Run(ctx, Config{
			GRPCAddr: "127.0.0.1:0", HTTPAddr: "127.0.0.1:0", MCPSocketPath: sock,
			Authenticator: refuseAll{}, Version: "test",
			Logger:   slog.New(slog.NewJSONHandler(io.Discard, nil)),
			Sessions: AgentSessions{Store: store, Clock: clock.Now, Ticks: ticks},
			Ready:    func(a Addrs) { ready <- a },
		})
	}()
	select {
	case <-ready:
	case err := <-result:
		t.Fatalf("Run returned before ready: %v", err)
	}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test-agent", Version: "test"}, nil).
		Connect(t.Context(), &mcp.StreamableClientTransport{
			Endpoint: "http://localhost/mcp", HTTPClient: unixClient(sock),
		}, nil)
	if err != nil {
		t.Fatal(err)
	}
	id := registerOver(t, cs)
	if e := waitForEvent(t, store, mcptransport.LocalCustomer, 1); e.Type != agentsession.TypeRegistered || e.Subject != id {
		t.Errorf("event 1: %s of %s, want the registration of %s", e.Type, e.Subject, id)
	}
	_ = cs.Close()

	clock.Advance(time.Hour)
	ticks <- clock.Now()
	if e := waitForEvent(t, store, mcptransport.LocalCustomer, 2); e.Type != agentsession.TypeStale || e.Subject != id {
		t.Errorf("event 2: %s of %s, want %s marked stale", e.Type, e.Subject, id)
	}
	cancel()
	if err := <-result; err != nil {
		t.Errorf("Run: %v", err)
	}
}

// In cluster mode a registered agent's session goes in its own customer's
// log, under its name, and the sweeper of that customer marks it stale.
func TestIntegrationClusterRecordsAnAgentsSessionInItsCustomer(t *testing.T) {
	store := memory.New()
	clock := &fakeClock{now: time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)}
	ticks := make(chan time.Time)
	c := startClusterWith(t, AgentSessions{Store: store, Clock: clock.Now, Ticks: ticks})
	resource := c.base + "/mcp"
	client := &http.Client{Transport: bearer{c.as.token(t, "build-bot", resource), c.client.Transport}}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "build-bot", Version: "test"}, nil).
		Connect(t.Context(), &mcp.StreamableClientTransport{Endpoint: resource, HTTPClient: client}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()
	id := registerOver(t, cs)
	e := waitForEvent(t, store, "acme", 1)
	if e.Type != agentsession.TypeRegistered || e.Subject != id || e.Actor != "agent:build-bot" {
		t.Errorf("acme's event 1: %s of %s by %s, want build-bot's registration of %s", e.Type, e.Subject, e.Actor, id)
	}
	if head, err := store.Head(t.Context(), mcptransport.LocalCustomer); err != nil || head.Seq != 0 {
		t.Errorf("the local customer's log is at seq %d (%v), want empty in cluster mode", head.Seq, err)
	}
	clock.Advance(time.Hour)
	ticks <- clock.Now()
	if e := waitForEvent(t, store, "acme", 2); e.Type != agentsession.TypeStale || e.Subject != id {
		t.Errorf("acme's event 2: %s of %s, want %s marked stale", e.Type, e.Subject, id)
	}
}
