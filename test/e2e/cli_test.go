//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// localBroker is a local-mode broker with an admin socket, an MCP socket
// and a data dir, which stops with SIGTERM when the test ends.
type localBroker struct {
	admin, mcp, data string
}

func startLocalBroker(t *testing.T) *localBroker {
	t.Helper()
	// A socket path is limited to about a hundred bytes, so the folder is
	// a short one rather than the test's own temp dir.
	base, err := os.MkdirTemp("", "dy")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(base) })
	b := &localBroker{
		admin: filepath.Join(base, "run", "admin.sock"), mcp: filepath.Join(base, "run", "mcp.sock"),
		data: filepath.Join(base, "data"),
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), 2*time.Minute)
	s := startLocalServer(ctx, t, b.mcp, b.data, "--socket", b.admin)
	t.Cleanup(func() {
		defer cancel()
		s.stop(t)
	})
	return b
}

// dy runs the command line with args as a person would, with their own
// config folder and no settings from the test's environment, and returns
// its exit status and what it printed.
func dy(t *testing.T, env []string, args ...string) (int, string, string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary, args...)
	cmd.Env = env
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	var exit *exec.ExitError
	switch {
	case errors.As(err, &exit):
		return exit.ExitCode(), stdout.String(), stderr.String()
	case err != nil:
		t.Fatalf("run dispatchyard %s: %v", strings.Join(args, " "), err)
	}
	return 0, stdout.String(), stderr.String()
}

// localEnv is the environment of a person using a local broker: the
// test's, without settings of its own, and a config folder of their own.
func localEnv(t *testing.T) []string {
	t.Helper()
	var env []string
	for _, kv := range os.Environ() {
		if name, _, _ := strings.Cut(kv, "="); !strings.HasPrefix(name, "DISPATCHYARD_") {
			env = append(env, kv)
		}
	}
	return append(env, "XDG_CONFIG_HOME="+t.TempDir())
}

// TestE2ECLIAgentsList lists the agents of a local broker over its admin
// socket after one registered through `dispatchyard mcp`, as text and as
// JSON.
func TestE2ECLIAgentsList(t *testing.T) {
	b := startLocalBroker(t)
	env := localEnv(t)
	raiseOnce(t.Context(), t, b.mcp, map[string]any{
		"question": "Deploy now?", "options": []string{"yes", "no"}, "holds_up": "the deploy", "level": "C",
	})

	code, out, errOut := dy(t, env, "agents", "list", "--socket", b.admin)
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if code != 0 || len(lines) != 2 || !strings.HasPrefix(lines[0], "NAME") || !strings.Contains(lines[1], " 1 ") {
		t.Fatalf("agents list: exit %d\n%s%s\nwant the header and one agent with one live session", code, out, errOut)
	}

	code, out, errOut = dy(t, append(env, "DISPATCHYARD_SOCKET="+b.admin), "agents", "list", "--json")
	if code != 0 || !strings.Contains(out, `"liveSessions": 1`) {
		t.Errorf("agents list --json: exit %d\n%s%s", code, out, errOut)
	}
}

// TestE2ECLIBlockers raises a blocker through `dispatchyard mcp` with text
// that tries to take over the terminal, then lists and shows it over the
// local broker's admin socket: the operator sees its question and options,
// and none of the escapes.
func TestE2ECLIBlockers(t *testing.T) {
	b := startLocalBroker(t)
	env := append(localEnv(t), "DISPATCHYARD_SOCKET="+b.admin)
	id := raiseOnce(t.Context(), t, b.mcp, map[string]any{
		"question": "Tag release 1.2 now?\x1b]0;owned\x07\x1b[2J", "options": []string{"tag it", "wait"},
		"holds_up": "the release", "level": "D",
	})

	code, out, errOut := dy(t, env, "blockers", "list", "--level", "D")
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if code != 0 || len(lines) != 2 || !strings.HasPrefix(lines[1], id+"  D      open") {
		t.Fatalf("blockers list: exit %d\n%s%s\nwant the open blocker %s", code, out, errOut, id)
	}
	if code, out, _ := dy(t, env, "blockers", "list", "--level", "A,B"); code != 0 || strings.Contains(out, id) {
		t.Errorf("blockers list --level A,B: exit %d, lists the level D blocker:\n%s", code, out)
	}

	code, out, errOut = dy(t, env, "blockers", "show", id)
	if code != 0 {
		t.Fatalf("blockers show: exit %d\n%s", code, errOut)
	}
	for _, want := range []string{"Question:\n  Tag release 1.2 now?\n", "Options:\n  1  tag it\n  2  wait\n", "Holds up  the release\n"} {
		if !strings.Contains(out, want) {
			t.Errorf("blockers show does not print %q:\n%s", want, out)
		}
	}
	if strings.ContainsAny(out, "\x1b\x07") {
		t.Errorf("blockers show printed the agent's escapes:\n%q", out)
	}
}
