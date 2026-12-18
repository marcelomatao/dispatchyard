//go:build e2e

package e2e

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/marcelomatao/dispatchyard/internal/transport/mcp/mcptest"
)

// TestE2EMCPOverStdio starts `dispatchyard server --mcp-socket`, then
// `dispatchyard mcp --socket` as an agent would, and lists the six tools
// through the SDK's client on that command's stdin and stdout. Closing its
// stdin ends the command cleanly, and SIGTERM stops the server.
func TestE2EMCPOverStdio(t *testing.T) {
	base, err := os.MkdirTemp("", "dy")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(base) })
	sock := filepath.Join(base, "run", "mcp.sock")

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	server := exec.CommandContext(ctx, binary, "server", "--mcp-socket", sock,
		"--grpc-addr", "127.0.0.1:0", "--http-addr", "127.0.0.1:0", "--metrics-addr", "")
	serverErr, err := server.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := server.Start(); err != nil {
		t.Fatal(err)
	}
	listening := make(chan string, 1)
	var logged strings.Builder
	logDone := make(chan struct{})
	go func() {
		defer close(logDone)
		scan := bufio.NewScanner(serverErr)
		for scan.Scan() {
			logged.WriteString(scan.Text() + "\n")
			var line struct {
				Msg       string `json:"msg"`
				MCPSocket string `json:"mcp_socket"`
			}
			if json.Unmarshal(scan.Bytes(), &line) == nil && line.Msg == "listening" {
				listening <- line.MCPSocket
			}
		}
	}()
	select {
	case got := <-listening:
		if got != sock {
			t.Errorf("the listening line names MCP socket %q, want %q", got, sock)
		}
	case <-logDone:
		_ = server.Wait()
		t.Fatalf("the server exited before listening:\n%s", logged.String())
	case <-ctx.Done():
		t.Fatal("the server did not start listening in time")
	}

	agentCmd := exec.CommandContext(ctx, binary, "mcp", "--socket", sock)
	var agentErr strings.Builder
	agentCmd.Stderr = &agentErr
	stdin, err := agentCmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := agentCmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := agentCmd.Start(); err != nil {
		t.Fatal(err)
	}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "e2e-agent", Version: "test"}, nil).
		Connect(ctx, &mcp.IOTransport{Reader: stdout, Writer: stdin}, nil)
	if err != nil {
		t.Fatalf("connect over stdio: %v\n%s", err, agentErr.String())
	}
	mcptest.CheckTools(t, cs)
	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "register", Arguments: map[string]any{}})
	if err != nil || !res.IsError {
		t.Errorf("register = (%+v, %v), want a tool error until it is built", res, err)
	}
	if err := cs.Close(); err != nil {
		t.Errorf("close the session: %v", err)
	}
	if err := agentCmd.Wait(); err != nil {
		t.Errorf("dispatchyard mcp exited with %v after its stdin closed, want 0:\n%s", err, agentErr.String())
	}

	if err := server.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	<-logDone
	if err := server.Wait(); err != nil {
		t.Fatalf("the server exited with %v after SIGTERM, want 0:\n%s", err, logged.String())
	}
}
