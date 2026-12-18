package dispatchyard

import (
	"context"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"golang.org/x/oauth2"

	"github.com/marcelomatao/dispatchyard/sdk/go/verify"
)

// stdioBrokerEnv makes the test binary, started by TestStdio, serve a broker
// with a heartbeat tool on its stdin and stdout instead of running tests.
const stdioBrokerEnv = "DISPATCHYARD_SDK_TEST_STDIO_BROKER"

// heartbeatServer is a broker whose heartbeat says it was reached over via.
func heartbeatServer(via string) *mcp.Server {
	s := mcp.NewServer(&mcp.Implementation{Name: "fake-broker", Version: "test"}, nil)
	s.AddTool(&mcp.Tool{Name: "heartbeat", InputSchema: map[string]any{"type": "object"}},
		func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return &mcp.CallToolResult{StructuredContent: map[string]any{"session_id": via, "stale_at": testNow}}, nil
		})
	return s
}

// serveStdioBroker serves heartbeatServer on the process's stdin and stdout
// until stdin closes.
func serveStdioBroker() int {
	if err := heartbeatServer("stdio").Run(context.Background(), &mcp.StdioTransport{}); err != nil {
		return 1
	}
	return 0
}

func heartbeatVia(t *testing.T, e Endpoint) string {
	t.Helper()
	c, err := Connect(t.Context(), Options{Endpoint: e, TrustedKeys: []verify.Key{testKey(t)}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := c.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	}()
	hb, err := c.Heartbeat(t.Context(), HeartbeatInput{SessionID: "s1"})
	if err != nil {
		t.Fatal(err)
	}
	return hb.SessionID
}

// Stdio starts the command and speaks MCP on its stdin and stdout.
func TestStdio(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(stdioBrokerEnv, "1")
	if got := heartbeatVia(t, Stdio(exe, "-test.run=^$")); got != "stdio" {
		t.Errorf("reached %q, want the stdio broker", got)
	}
}

// Socket speaks streamable HTTP over the Unix socket.
func TestSocket(t *testing.T) {
	dir, err := os.MkdirTemp("", "dy-sdk") // short: a socket path has a length limit
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "mcp.sock")
	lis, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.Handle("/mcp", mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server {
		return heartbeatServer("socket")
	}, nil))
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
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
	if got := heartbeatVia(t, Socket(sock)); got != "socket" {
		t.Errorf("reached %q, want the socket broker", got)
	}
}

// HTTPS never sends a token anywhere but an https URL.
func TestHTTPSRefusesAnythingButHTTPS(t *testing.T) {
	tokens := oauth2.StaticTokenSource(&oauth2.Token{AccessToken: "test-token"})
	for _, tc := range []struct {
		url    string
		tokens oauth2.TokenSource
	}{
		{"http://broker.example.invalid/mcp", tokens},
		{"broker.example.invalid/mcp", tokens},
		{"https:///mcp", tokens},
		{"https://broker.example.invalid/mcp", nil},
	} {
		_, err := Connect(t.Context(), Options{
			Endpoint: HTTPS(tc.url, tc.tokens, nil), TrustedKeys: []verify.Key{testKey(t)},
		})
		if err == nil || strings.Contains(err.Error(), "test-token") {
			t.Errorf("Connect to %q: %v, want a refusal that does not show the token", tc.url, err)
		}
	}
}
