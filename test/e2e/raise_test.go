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

// localServer is a running `dispatchyard server` in local mode.
type localServer struct {
	cmd     *exec.Cmd
	logged  *strings.Builder
	logDone chan struct{}
}

// startLocalServer starts the server with an MCP socket, a data dir and
// more flags, and waits until it listens.
func startLocalServer(ctx context.Context, t *testing.T, sock, data string, more ...string) *localServer {
	t.Helper()
	cmd := exec.CommandContext(ctx, binary, append([]string{"server", "--mcp-socket", sock, "--data-dir", data,
		"--grpc-addr", "127.0.0.1:0", "--http-addr", "127.0.0.1:0", "--metrics-addr", ""}, more...)...)
	stderr, err := cmd.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	s := &localServer{cmd: cmd, logged: &strings.Builder{}, logDone: make(chan struct{})}
	listening := make(chan struct{})
	go func() {
		defer close(s.logDone)
		scan := bufio.NewScanner(stderr)
		for scan.Scan() {
			s.logged.WriteString(scan.Text() + "\n")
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
	case <-s.logDone:
		_ = cmd.Wait()
		t.Fatalf("the server exited before listening:\n%s", s.logged.String())
	case <-ctx.Done():
		t.Fatal("the server did not start listening in time")
	}
	return s
}

// stop stops the server with SIGTERM and checks it exits cleanly.
func (s *localServer) stop(t *testing.T) {
	t.Helper()
	if err := s.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	<-s.logDone
	if err := s.cmd.Wait(); err != nil {
		t.Fatalf("the server exited with %v after SIGTERM, want 0:\n%s", err, s.logged.String())
	}
}

// raiseOnce starts a `dispatchyard mcp` agent on sock that registers and
// raises the blocker args describe in its new session, and returns the
// blocker's id.
func raiseOnce(ctx context.Context, t *testing.T, sock string, args map[string]any) string {
	t.Helper()
	agent := exec.CommandContext(ctx, binary, "mcp", "--socket", sock)
	stdin, err := agent.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := agent.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := agent.Start(); err != nil {
		t.Fatal(err)
	}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "e2e-agent", Version: "test"}, nil).
		Connect(ctx, &mcp.IOTransport{Reader: stdout, Writer: stdin}, nil)
	if err != nil {
		t.Fatalf("connect over stdio: %v", err)
	}
	result := func(name string, args map[string]any, out any) {
		t.Helper()
		res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
		if err != nil || res.IsError {
			t.Fatalf("%s = (%+v, %v)", name, res, err)
		}
		b, err := json.Marshal(res.StructuredContent)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(b, out); err != nil {
			t.Fatalf("%s's result %s: %v", name, b, err)
		}
	}
	var reg struct {
		SessionID string `json:"session_id"`
	}
	result("register", map[string]any{}, &reg)
	args["session_id"] = reg.SessionID
	var out struct {
		BlockerID string `json:"blocker_id"`
	}
	result("raise_blocker", args, &out)
	if err := cs.Close(); err != nil {
		t.Errorf("close the session: %v", err)
	}
	if err := agent.Wait(); err != nil {
		t.Errorf("dispatchyard mcp: %v", err)
	}
	return out.BlockerID
}

// TestE2ERaiseBlockerSurvivesARestart starts the server with a data dir,
// raises a blocker through `dispatchyard mcp`, restarts the server and
// raises the same blocker from a new session: it is taken for a repeat and
// gets the first id, which needs the restarted server to open what the
// first one sealed. The master key is its owner's only, and the log holds
// the two registrations and the one blocker in a sound chain.
func TestE2ERaiseBlockerSurvivesARestart(t *testing.T) {
	base, err := os.MkdirTemp("", "dy")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(base) })
	sock := filepath.Join(base, "run", "mcp.sock")
	data := filepath.Join(base, "data")
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()

	args := func() map[string]any {
		return map[string]any{
			"question": "Tag release 1.2 now?", "options": []string{"tag it", "wait"},
			"holds_up": "the release", "level": "D",
		}
	}
	server := startLocalServer(ctx, t, sock, data)
	first := raiseOnce(ctx, t, sock, args())
	server.stop(t)
	if first == "" {
		t.Fatal("no blocker id")
	}
	info, err := os.Stat(filepath.Join(data, "master.key"))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("master.key: %v, %v; want mode 0600", info, err)
	}

	server = startLocalServer(ctx, t, sock, data)
	again := raiseOnce(ctx, t, sock, args())
	server.stop(t)
	if again != first {
		t.Errorf("raised again after a restart: %s, want the first blocker %s", again, first)
	}

	out, err := exec.CommandContext(t.Context(), binary, "ctl", "log", "verify",
		"--sqlite", filepath.Join(data, "events.db"), "--customer", "local").Output()
	if err != nil || string(out) != "customer \"local\": sound, 3 events\n" {
		t.Errorf("log verify = %q, %v; want the local log sound with three events", out, err)
	}
}
