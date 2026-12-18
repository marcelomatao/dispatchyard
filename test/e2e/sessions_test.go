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
)

// TestE2ERegisterIsRecordedInTheLocalLog starts `dispatchyard server` with
// a data dir and an MCP socket, registers an agent session through
// `dispatchyard mcp`, stops the server with SIGTERM, and checks with
// `dispatchyard ctl log verify` that the local log holds the registration
// in a sound chain.
func TestE2ERegisterIsRecordedInTheLocalLog(t *testing.T) {
	base, err := os.MkdirTemp("", "dy")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(base) })
	sock := filepath.Join(base, "run", "mcp.sock")
	data := filepath.Join(base, "data")

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	server := exec.CommandContext(ctx, binary, "server", "--mcp-socket", sock, "--data-dir", data,
		"--grpc-addr", "127.0.0.1:0", "--http-addr", "127.0.0.1:0", "--metrics-addr", "")
	serverErr, err := server.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := server.Start(); err != nil {
		t.Fatal(err)
	}
	listening := make(chan struct{})
	var logged strings.Builder
	logDone := make(chan struct{})
	go func() {
		defer close(logDone)
		scan := bufio.NewScanner(serverErr)
		for scan.Scan() {
			logged.WriteString(scan.Text() + "\n")
			var line struct {
				Msg string `json:"msg"`
			}
			if json.Unmarshal(scan.Bytes(), &line) == nil && line.Msg == "listening" {
				close(listening)
			}
		}
	}()
	select {
	case <-listening:
	case <-logDone:
		_ = server.Wait()
		t.Fatalf("the server exited before listening:\n%s", logged.String())
	case <-ctx.Done():
		t.Fatal("the server did not start listening in time")
	}

	agentCmd := exec.CommandContext(ctx, binary, "mcp", "--socket", sock)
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
		t.Fatalf("connect over stdio: %v", err)
	}
	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "register", Arguments: map[string]any{"label": "e2e"}})
	if err != nil || res.IsError {
		t.Fatalf("register = (%+v, %v)", res, err)
	}
	b, err := json.Marshal(res.StructuredContent)
	if err != nil {
		t.Fatal(err)
	}
	var reg struct {
		SessionID        string `json:"session_id"`
		HeartbeatSeconds int    `json:"heartbeat_seconds"`
	}
	if err := json.Unmarshal(b, &reg); err != nil || reg.SessionID == "" || reg.HeartbeatSeconds != 30 {
		t.Errorf("register's result %s (%v), want a session and a heartbeat every 30 seconds", b, err)
	}
	if err := cs.Close(); err != nil {
		t.Errorf("close the session: %v", err)
	}
	if err := agentCmd.Wait(); err != nil {
		t.Errorf("dispatchyard mcp: %v", err)
	}
	if err := server.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	<-logDone
	if err := server.Wait(); err != nil {
		t.Fatalf("the server exited with %v after SIGTERM, want 0:\n%s", err, logged.String())
	}

	out, err := exec.CommandContext(t.Context(), binary, "ctl", "log", "verify",
		"--sqlite", filepath.Join(data, "events.db"), "--customer", "local").Output()
	if err != nil || string(out) != "customer \"local\": sound, 1 events\n" {
		t.Errorf("log verify = %q, %v; want the local log sound with one event", out, err)
	}
}
