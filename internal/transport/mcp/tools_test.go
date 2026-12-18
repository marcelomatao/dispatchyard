package mcptransport

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/marcelomatao/dispatchyard/internal/agentsession"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/store/memory"
)

var t0 = time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)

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

var buildBot = Caller{Customer: "acme", Agent: "build-bot", Owner: "ops"}

// callAs calls a tool's handler as an HTTP transport would hand it a call
// from caller (none when nil).
func callAs[In, Out any](t *testing.T, h mcp.ToolHandlerFor[In, Out], caller *Caller, in In) (Out, error) {
	t.Helper()
	header := http.Header{}
	if caller != nil {
		rec := withCaller(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { header = r.Header }),
			func(*http.Request) (Caller, bool) { return *caller, true })
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://localhost/mcp", nil)
		if err != nil {
			t.Fatal(err)
		}
		rec.ServeHTTP(nil, req)
	}
	_, out, err := h(t.Context(), &mcp.CallToolRequest{Extra: &mcp.RequestExtra{Header: header}}, in)
	return out, err
}

func newTools(store eventlog.Store, clock *fakeClock) *tools {
	return newToolSet(ServerOptions{Log: store, Clock: clock.Now, HeartbeatEvery: 10 * time.Second, MissedBeats: 3})
}

// register starts a session in the caller's own log and tells the agent
// how often to heartbeat and when it goes stale.
func TestRegisterRecordsASessionForTheCaller(t *testing.T) {
	store, clock := memory.New(), &fakeClock{now: t0}
	out, err := callAs(t, newTools(store, clock).register(), &buildBot, registerIn{Label: "release 1.2"})
	if err != nil {
		t.Fatalf("register: %v", err)
	}
	if out.SessionID == "" || out.HeartbeatSeconds != 10 || out.StaleAt != "2026-12-18T09:00:30Z" {
		t.Errorf("register = %+v", out)
	}
	events, err := store.Read(t.Context(), "acme", 1, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 || events[0].Type != agentsession.TypeRegistered || events[0].Subject != out.SessionID ||
		events[0].Actor != "agent:build-bot" {
		t.Errorf("acme's log: %+v", events)
	}
}

// heartbeat moves the deadline on for the caller's own session, and refuses
// any other session without saying whether it exists.
func TestHeartbeatForTheCallersOwnSession(t *testing.T) {
	store, clock := memory.New(), &fakeClock{now: t0}
	ts := newTools(store, clock)
	reg, err := callAs(t, ts.register(), &buildBot, registerIn{})
	if err != nil {
		t.Fatal(err)
	}
	clock.Advance(7 * time.Second)
	out, err := callAs(t, ts.heartbeat(), &buildBot, heartbeatIn{SessionID: reg.SessionID, Doing: "testing"})
	if err != nil {
		t.Fatalf("heartbeat: %v", err)
	}
	if out.SessionID != reg.SessionID || out.StaleAt != "2026-12-18T09:00:37Z" {
		t.Errorf("heartbeat = %+v", out)
	}
	other := Caller{Customer: "acme", Agent: "docs-bot", Owner: "ops"}
	for name, c := range map[string]struct {
		who Caller
		id  string
	}{
		"another agent's session": {other, reg.SessionID},
		"no such session":         {buildBot, "nope"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := callAs(t, ts.heartbeat(), &c.who, heartbeatIn{SessionID: c.id})
			if err == nil || !strings.Contains(err.Error(), "no session "+c.id+" of this agent") {
				t.Errorf("heartbeat: %v, want no session of this agent", err)
			}
		})
	}
}

// A call that no transport vouched for, and a failure of the log, are
// refused with a message that names no internals.
func TestToolsRefuseCallsTheyCannotServe(t *testing.T) {
	ts := newTools(failingLog{}, &fakeClock{now: t0})
	if _, err := callAs(t, ts.register(), nil, registerIn{}); err == nil ||
		!strings.Contains(err.Error(), "cannot tell who is calling") {
		t.Errorf("register with no caller: %v", err)
	}
	_, err := callAs(t, ts.register(), &buildBot, registerIn{})
	if err == nil || !strings.Contains(err.Error(), "could not record") || strings.Contains(err.Error(), "/var/lib") {
		t.Errorf("register on a failing log: %v", err)
	}
}

// failingLog is a log whose every read fails.
type failingLog struct{ eventlog.Store }

var errDisk = errors.New("the disk at /var/lib/dy is gone")

func (failingLog) Read(context.Context, eventlog.CustomerID, uint64, int) ([]eventlog.Event, error) {
	return nil, errDisk
}
