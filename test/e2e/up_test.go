//go:build e2e

package e2e

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// startUp runs `dispatchyard up` with args as the person whose folder HOME
// is, waits until it says how to stop it, and returns what it printed until
// then and how to stop it.
func startUp(t *testing.T, args ...string) (said string, stop func()) {
	t.Helper()
	said, p, end := startUpWith(t, binary, append([]string{"up"}, args...)...)
	return said, func() {
		t.Helper()
		if err := p.Signal(syscall.SIGINT); err != nil {
			t.Fatal(err)
		}
		end()
	}
}

// startUpWith runs a command line that starts `dispatchyard up`, and returns
// what it printed until it said how to stop it, its process, and what waits
// for it to stop cleanly.
func startUpWith(t *testing.T, name string, args ...string) (said string, p *os.Process, end func()) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), time.Minute)
	cmd := exec.CommandContext(ctx, name, args...)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	out := bufio.NewReader(stdout)
	for !strings.Contains(said, "Press Ctrl-C to stop it.") {
		line, err := out.ReadString('\n')
		said += line
		if err != nil {
			_ = cmd.Wait()
			t.Fatalf("dispatchyard up ended: %v\n%s%s", err, said, stderr.String())
		}
	}
	return said, cmd.Process, func() {
		t.Helper()
		defer cancel()
		rest, _ := io.ReadAll(out)
		if err := cmd.Wait(); err != nil || !strings.Contains(string(rest), "Dispatchyard stopped.") {
			t.Errorf("stopping dispatchyard up: %v, %q, %q", err, rest, stderr.String())
		}
	}
}

// upHome makes a new person's folder their HOME, with nothing of
// Dispatchyard's in the environment, and returns it.
func upHome(t *testing.T) string {
	t.Helper()
	// A socket's path is short, so the folder is a short one.
	dir, err := os.MkdirTemp("", "dy")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	t.Setenv("HOME", dir)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(dir, ".config"))
	for _, name := range []string{"DISPATCHYARD_HOME", "DISPATCHYARD_SOCKET", "DISPATCHYARD_MODE"} {
		t.Setenv(name, "")
		if err := os.Unsetenv(name); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// A terminal that closes stops the broker cleanly, and nohup keeps it
// running.
func TestE2EUpWithoutItsTerminal(t *testing.T) {
	dir := upHome(t)
	hangUp := func(p *os.Process) {
		t.Helper()
		if err := p.Signal(syscall.SIGHUP); err != nil {
			t.Fatal(err)
		}
	}
	_, p, end := startUpWith(t, binary, "up")
	hangUp(p)
	end()

	_, p, end = startUpWith(t, "nohup", binary, "up")
	hangUp(p)
	time.Sleep(500 * time.Millisecond) // time enough to stop, if it did
	if code, _, errOut := dy(t, os.Environ(), "customers", "list", "--socket", filepath.Join(dir, ".dispatchyard", "run", "admin.sock")); code != 0 {
		t.Errorf("after the terminal of nohup closed: exit %d, %q, want the broker there", code, errOut)
	}
	if err := p.Signal(syscall.SIGINT); err != nil {
		t.Fatal(err)
	}
	end()
}

// A new person runs one command, and everything else finds the broker with
// no flag: an agent through the settings it printed, a leased step, and the
// person's own answer. The next start goes on from the same log.
func TestE2EUp(t *testing.T) {
	dir := upHome(t)
	if code, _, errOut := dy(t, os.Environ(), "mcp"); code != 2 || !strings.Contains(errOut, "dispatchyard up") {
		t.Errorf("mcp with no broker: exit %d, %q", code, errOut)
	}
	if code, _, errOut := dy(t, os.Environ(), "blockers", "list"); code == 0 || !strings.Contains(errOut, "dispatchyard up") {
		t.Errorf("blockers list with no broker: exit %d, %q", code, errOut)
	}

	said, stop := startUp(t, "--customer", "shop", "--machine", "Ana's Laptop")
	home := filepath.Join(dir, ".dispatchyard")
	if !strings.Contains(said, "set up and running") || !strings.Contains(said, home) || !strings.Contains(said, "as ana-s-laptop.") {
		t.Errorf("the first start said:\n%s", said)
	}
	var agent struct {
		MCPServers map[string]struct {
			Command string
			Args    []string
		} `json:"mcpServers"`
	}
	for line := range strings.Lines(said) {
		if strings.Contains(line, "mcpServers") {
			if err := json.Unmarshal([]byte(line), &agent); err != nil {
				t.Error(err)
			}
		}
	}
	if s := agent.MCPServers["dispatchyard"]; s.Command != binary || len(s.Args) != 1 || s.Args[0] != "mcp" {
		t.Errorf("the agent's settings = %+v", agent)
	}
	if code, out, _ := dy(t, os.Environ(), "up"); code != 0 || !strings.Contains(out, "running already") {
		t.Errorf("a second up: exit %d, %q", code, out)
	}
	if code, out, errOut := dy(t, os.Environ(), "customers", "list"); code != 0 || !strings.Contains(out, "shop") {
		t.Errorf("customers list: exit %d, %q, %q", code, out, errOut)
	}
	stop()

	// Small floors, so that any computer has the room.
	settings := map[string]string{}
	b, err := os.ReadFile(filepath.Join(home, "settings.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &settings); err != nil {
		t.Fatal(err)
	}
	settings["lease_policy_file"] = filepath.Join(home, "leases.json")
	if b, err = json.Marshal(settings); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string]string{"settings.json": string(b),
		"leases.json": `{"floors": {"test": {"memory_bytes": 67108864, "disk_bytes": 1048576}}, "tight_at_percent": 100, "eased_at_percent": 99}`} {
		if err := os.WriteFile(filepath.Join(home, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	said, stop = startUp(t)
	defer stop()
	if strings.Contains(said, "set up and") {
		t.Errorf("the second start said:\n%s", said)
	}

	var reg struct {
		SessionID string `json:"session_id"`
	}
	callTool(t.Context(), t, "", "register", map[string]any{"label": "first"}, &reg)
	var l struct {
		LeaseID    string `json:"lease_id"`
		State      string `json:"state"`
		Machine    string `json:"machine"`
		Reason     string `json:"reason"`
		StartToken string `json:"start_token"`
	}
	callTool(t.Context(), t, "", "request_lease", map[string]any{"session_id": reg.SessionID, "kind": "test", "repo": "shop", "command": "echo it ran"}, &l)
	host, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	// The first start had another name for this computer, which its log still
	// has as a machine with room.
	if l.State != "granted" || l.Machine == "ana-s-laptop" {
		t.Fatalf("request_lease = %+v, want it granted on this computer, %s", l, host)
	}
	env := append(os.Environ(), "DISPATCHYARD_START_TOKEN="+l.StartToken)
	code, out, errOut := dy(t, env, "exec", "--lease", l.LeaseID, "--", "sh", "-c", "echo it ran; exit 7")
	if code != 7 || out != "it ran\n" {
		t.Errorf("exec: exit %d, %q, %q, want the step's own", code, out, errOut)
	}
	if code, _, errOut := dy(t, env, "exec", "--lease", l.LeaseID, "--", "true"); code != 1 || !strings.Contains(errOut, "running") {
		t.Errorf("exec again: exit %d, %q, want a refusal", code, errOut)
	}
	var raised struct {
		BlockerID string `json:"blocker_id"`
	}
	callTool(t.Context(), t, "", "raise_blocker", map[string]any{"session_id": reg.SessionID, "question": "Ship it?",
		"options": []string{"yes", "no"}, "holds_up": "the release", "level": "C",
		"evidence": []map[string]any{{"text": "tests pass", "seen_at": time.Now().UTC().Format(time.RFC3339)}}}, &raised)
	if code, out, errOut := dy(t, os.Environ(), "blockers", "answer", "--option", "1", raised.BlockerID); code != 0 {
		t.Errorf("blockers answer: exit %d, %q, %q", code, out, errOut)
	}
}
