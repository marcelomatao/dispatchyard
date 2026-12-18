//go:build integration

package mcptransport

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/marcelomatao/dispatchyard/internal/agentsession"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/identity/local"
	"github.com/marcelomatao/dispatchyard/internal/store/sqlite"
)

// serveWithLog serves a broker that records to store on a new socket until
// the test ends, and returns the socket's path.
func serveWithLog(t *testing.T, opts ServerOptions) string {
	t.Helper()
	sock := socketPath(t)
	lis, err := local.Listen(t.Context(), sock, local.Options{})
	if err != nil {
		t.Fatal(err)
	}
	s, err := NewServer(opts)
	if err != nil {
		t.Fatal(err)
	}
	srv := NewSocketServer(s, SocketOptions{})
	done := make(chan error, 1)
	go func() { done <- srv.Serve(lis) }()
	t.Cleanup(func() {
		if err := srv.Shutdown(context.WithoutCancel(t.Context())); err != nil {
			t.Errorf("shutdown: %v", err)
		}
		if err := <-done; !errors.Is(err, http.ErrServerClosed) {
			t.Errorf("serve: %v", err)
		}
	})
	return sock
}

// connectSocket connects an MCP client to the broker on sock, as an agent
// of the socket's owner does.
func connectSocket(t *testing.T, sock string) *mcp.ClientSession {
	t.Helper()
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test-agent", Version: "test"}, nil).
		Connect(t.Context(), &mcp.StreamableClientTransport{
			Endpoint: "http://localhost" + Path, HTTPClient: unixHTTPClient(sock), MaxRetries: 1,
		}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return cs
}

// call calls a tool and decodes its structured result into out, failing
// the test on any error.
func call(t *testing.T, cs *mcp.ClientSession, tool string, args map[string]any, out any) {
	t.Helper()
	res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: tool, Arguments: args})
	if err != nil {
		t.Fatalf("%s: %v", tool, err)
	}
	if res.IsError {
		t.Fatalf("%s: %s", tool, text(res))
	}
	b, err := json.Marshal(res.StructuredContent)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, out); err != nil {
		t.Fatalf("%s: structured content %s: %v", tool, b, err)
	}
}

// An agent on the socket registers and heartbeats, then stops; the
// sweeper marks its session stale. Each step is an event in the local
// customer's SQLite log, and the view built from the log shows it.
func TestIntegrationSocketAgentRegistersHeartbeatsAndGoesStale(t *testing.T) {
	store, err := sqlite.Open(t.Context(), filepath.Join(t.TempDir(), "events.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	clock := &fakeClock{now: t0}
	cs := connectSocket(t, serveWithLog(t, ServerOptions{
		Version: "test", Log: store, Clock: clock.Now, HeartbeatEvery: 10 * time.Second, MissedBeats: 3,
	}))

	var reg registerOut
	call(t, cs, "register", map[string]any{"label": "release 1.2"}, &reg)
	if reg.HeartbeatSeconds != 10 || reg.StaleAt != "2026-12-18T09:00:30Z" {
		t.Errorf("register = %+v", reg)
	}
	clock.Advance(10 * time.Second)
	var beat heartbeatOut
	call(t, cs, "heartbeat", map[string]any{"session_id": reg.SessionID, "doing": "running tests"}, &beat)
	if beat.SessionID != reg.SessionID || beat.StaleAt != "2026-12-18T09:00:40Z" {
		t.Errorf("heartbeat = %+v", beat)
	}

	sweeper := agentsession.NewSweeper(store, agentsession.SweeperOptions{
		Clock: clock.Now, Customers: []eventlog.CustomerID{LocalCustomer},
	})
	clock.Advance(29 * time.Second)
	if n, err := sweeper.Sweep(t.Context()); err != nil || n != 0 {
		t.Fatalf("Sweep before the deadline = %d, %v", n, err)
	}
	clock.Advance(time.Second)
	if n, err := sweeper.Sweep(t.Context()); err != nil || n != 1 {
		t.Fatalf("Sweep at the deadline = %d, %v; want 1 session marked", n, err)
	}

	sessions := agentsession.New(store, agentsession.Options{})
	var got agentsession.Session
	var agents []agentsession.AgentSummary
	if err := sessions.Read(t.Context(), LocalCustomer, func(v *agentsession.View) {
		got, _ = v.Session(reg.SessionID)
		agents = v.Agents()
	}); err != nil {
		t.Fatal(err)
	}
	if !got.Stale || got.Label != "release 1.2" || got.Doing != "running tests" || got.Agent != LocalAgent {
		t.Errorf("the session in the view: %+v", got)
	}
	if len(agents) != 1 || agents[0].Stale != 1 || agents[0].Live != 0 {
		t.Errorf("agents in the view: %+v", agents)
	}
	events, err := store.Read(t.Context(), LocalCustomer, 1, 10)
	if err != nil {
		t.Fatal(err)
	}
	var types []string
	for _, e := range events {
		types = append(types, e.Type)
	}
	want := []string{agentsession.TypeRegistered, agentsession.TypeHeartbeat, agentsession.TypeStale}
	if len(types) != len(want) || types[0] != want[0] || types[1] != want[1] || types[2] != want[2] {
		t.Errorf("the log holds %v, want %v", types, want)
	}

	// The agent comes back: its next heartbeat brings the session back.
	call(t, cs, "heartbeat", map[string]any{"session_id": reg.SessionID}, &beat)
	if err := sessions.Read(t.Context(), LocalCustomer, func(v *agentsession.View) {
		got, _ = v.Session(reg.SessionID)
	}); err != nil {
		t.Fatal(err)
	}
	if got.Stale {
		t.Errorf("the session is still stale after a heartbeat: %+v", got)
	}
}

// An agent started as a command registers through the stdio bridge: the
// broker sees the socket's owner calling.
func TestIntegrationStdioAgentRegisters(t *testing.T) {
	store, err := sqlite.Open(t.Context(), filepath.Join(t.TempDir(), "events.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	a := startStdio(t, serveWithLog(t, ServerOptions{Version: "test", Log: store}))
	var reg registerOut
	call(t, a.cs, "register", map[string]any{}, &reg)
	events, err := store.Read(t.Context(), LocalCustomer, 1, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 || events[0].Subject != reg.SessionID || events[0].Actor != "agent:"+LocalAgent {
		t.Errorf("the local log holds %+v", events)
	}
}

// forgingTransport writes a caller of its choosing into every request.
type forgingTransport struct{ next http.RoundTripper }

func (f forgingTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set(callerHeader, `{"customer":"globex","agent":"admin-bot","owner":"mallory"}`)
	return f.next.RoundTrip(r)
}

// A client that writes its own caller into its requests still calls as the
// socket's owner: its session lands in the local customer's log, and
// globex's log stays empty.
func TestIntegrationAClientCannotChooseItsCaller(t *testing.T) {
	store, err := sqlite.Open(t.Context(), filepath.Join(t.TempDir(), "events.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	sock := serveWithLog(t, ServerOptions{Version: "test", Log: store})
	client := unixHTTPClient(sock)
	client.Transport = forgingTransport{client.Transport}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "forger", Version: "test"}, nil).
		Connect(t.Context(), &mcp.StreamableClientTransport{
			Endpoint: "http://localhost" + Path, HTTPClient: client, MaxRetries: 1,
		}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()
	var reg registerOut
	call(t, cs, "register", map[string]any{}, &reg)
	if head, err := store.Head(t.Context(), "globex"); err != nil || head.Seq != 0 {
		t.Errorf("globex's log is at seq %d (%v), want empty", head.Seq, err)
	}
	if head, err := store.Head(t.Context(), LocalCustomer); err != nil || head.Seq != 1 {
		t.Errorf("the local log is at seq %d (%v), want the one registration", head.Seq, err)
	}
}
