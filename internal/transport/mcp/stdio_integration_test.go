//go:build integration

package mcptransport

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/marcelomatao/dispatchyard/internal/identity/local"
	"github.com/marcelomatao/dispatchyard/internal/transport/mcp/mcptest"
)

// socketPath returns a path for a socket in a new private directory. A
// socket path is limited to about a hundred bytes, so it is a short one
// rather than under the test's own temp dir.
func socketPath(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "dy")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return filepath.Join(dir, "run", "mcp.sock")
}

// serveBroker serves the broker's MCP server on a new socket until the
// test ends, and returns the socket's path.
func serveBroker(t *testing.T) string {
	t.Helper()
	sock, stop := startBroker(t)
	t.Cleanup(stop)
	return sock
}

// startBroker serves the broker's MCP server on a new socket, and returns
// the socket's path and a function that stops it.
func startBroker(t *testing.T) (string, func()) {
	t.Helper()
	sock := socketPath(t)
	lis, err := local.Listen(t.Context(), sock, local.Options{})
	if err != nil {
		t.Fatal(err)
	}
	s, err := NewServer(ServerOptions{Version: "test"})
	if err != nil {
		t.Fatal(err)
	}
	srv := NewSocketServer(s, SocketOptions{})
	done := make(chan error, 1)
	go func() { done <- srv.Serve(lis) }()
	return sock, func() {
		if err := srv.Shutdown(context.WithoutCancel(t.Context())); err != nil {
			t.Errorf("shutdown: %v", err)
		}
		if err := <-done; !errors.Is(err, http.ErrServerClosed) {
			t.Errorf("serve: %v", err)
		}
	}
}

// stdioAgent is an agent that started the stdio bridge: a client session on the
// bridge's stdin and stdout, and the bridge's result.
type stdioAgent struct {
	cs     *mcp.ClientSession
	result chan error
}

// startStdio starts ServeStdio for the socket sock on pipes, and connects
// an MCP client to it as an agent would.
func startStdio(t *testing.T, sock string) *stdioAgent {
	t.Helper()
	agentIn, bridgeOut := io.Pipe()
	bridgeIn, agentOut := io.Pipe()
	a := &stdioAgent{result: make(chan error, 1)}
	go func() {
		// The test's context ends before its cleanups, which end the bridge.
		a.result <- ServeStdio(context.WithoutCancel(t.Context()), StdioOptions{
			SocketPath: sock, In: bridgeIn, Out: bridgeOut, Version: "test",
		})
	}()
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test-agent", Version: "test"}, nil).
		Connect(t.Context(), &mcp.IOTransport{Reader: agentIn, Writer: agentOut}, nil)
	if err != nil {
		t.Fatal(err)
	}
	a.cs = cs
	// The agent closing its end, as when it exits, ends the bridge.
	t.Cleanup(func() {
		_ = cs.Close()
		if err := <-a.result; err != nil {
			t.Errorf("ServeStdio: %v", err)
		}
	})
	return a
}

// An agent that starts the bridge lists the broker's six tools on its
// stdin and stdout.
func TestIntegrationStdioListsTheBrokersTools(t *testing.T) {
	mcptest.CheckTools(t, startStdio(t, serveBroker(t)).cs)
}

// Calls go through to the broker and its answers come back unchanged: the
// broker checks the arguments, not the bridge.
func TestIntegrationStdioForwardsCalls(t *testing.T) {
	a := startStdio(t, serveBroker(t))
	for name, c := range map[string]struct {
		args map[string]any
		want string
	}{
		"a call the broker cannot do yet": {map[string]any{"session_id": "s1"}, "heartbeat is not available yet"},
		"arguments the schema refuses":    {map[string]any{"session_id": "s1", "extra": 1}, "extra"},
	} {
		t.Run(name, func(t *testing.T) {
			res, err := a.cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "heartbeat", Arguments: c.args})
			if err != nil {
				t.Fatalf("CallTool: %v", err)
			}
			if got := text(res); !res.IsError || !strings.Contains(got, c.want) {
				t.Errorf("result %q (error %v), want an error that says %q", got, res.IsError, c.want)
			}
		})
	}
}

// When the broker stops, the bridge ends too, so the agent sees its
// server go rather than calls that hang.
func TestIntegrationStdioEndsWhenTheBrokerStops(t *testing.T) {
	sock, stop := startBroker(t)
	agentIn, bridgeOut := io.Pipe()
	bridgeIn, agentOut := io.Pipe()
	result := make(chan error, 1)
	go func() {
		result <- ServeStdio(t.Context(), StdioOptions{SocketPath: sock, In: bridgeIn, Out: bridgeOut})
	}()
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test-agent", Version: "test"}, nil).
		Connect(t.Context(), &mcp.IOTransport{Reader: agentIn, Writer: agentOut}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()
	stop()
	select {
	case err := <-result:
		if err == nil || !strings.Contains(err.Error(), "the broker ended the session") {
			t.Errorf("ServeStdio = %v, want an error that says the broker ended the session", err)
		}
	case <-time.After(time.Minute):
		t.Fatal("the bridge still runs a minute after the broker stopped")
	}
	// The bridge closed the agent's stdout, so the agent's session ends.
	_ = cs.Wait()
}

// With no broker on the socket, the bridge stops at once and says how to
// start one, writing nothing on stdout.
func TestIntegrationStdioWithoutABroker(t *testing.T) {
	sock := socketPath(t)
	var out strings.Builder
	err := ServeStdio(t.Context(), StdioOptions{
		SocketPath: sock, In: io.NopCloser(strings.NewReader("")), Out: nopWriteCloser{&out},
	})
	if err == nil || !strings.Contains(err.Error(), "--mcp-socket "+sock) {
		t.Errorf("ServeStdio = %v, want an error that says to start the server with --mcp-socket %s", err, sock)
	}
	if out.Len() != 0 {
		t.Errorf("the bridge wrote %q on stdout", out.String())
	}
}

type nopWriteCloser struct{ io.Writer }

func (nopWriteCloser) Close() error { return nil }
