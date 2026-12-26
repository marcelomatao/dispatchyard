//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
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

// TestE2ECLIAnswer answers a level D blocker from the command line over
// the local broker's admin socket, by the number of its option, and checks
// that the waiting agent gets the same signed answer through
// wait_for_answer, that blockers show and list see it answered, and that
// log verify finds the log sound.
func TestE2ECLIAnswer(t *testing.T) {
	b := startLocalBroker(t)
	env := append(localEnv(t), "DISPATCHYARD_SOCKET="+b.admin)
	id := raiseOnce(t.Context(), t, b.mcp, map[string]any{
		"question": "Tag release 1.2 now?", "options": []string{"tag it", "wait"},
		"holds_up": "the release", "level": "D",
	})

	if code, _, errOut := dy(t, env, "blockers", "answer", id, "--option", "3"); code != 2 ||
		!strings.Contains(errOut, "options 1 to 2") {
		t.Errorf("answer with option 3 of 2: exit %d, %q; want a usage error", code, errOut)
	}
	code, out, errOut := dy(t, env, "blockers", "answer", id, "--option", "2", "--note", "after the freeze", "--json")
	if code != 0 {
		t.Fatalf("blockers answer: exit %d\n%s%s", code, out, errOut)
	}
	var given struct {
		Option, AnsweredBy, SignInMethod, Signature, Reason string
	}
	if err := json.Unmarshal([]byte(out), &given); err != nil {
		t.Fatalf("blockers answer --json printed %q: %v", out, err)
	}
	if given.Option != "wait" || given.SignInMethod != "local-socket" || given.Reason != "after the freeze" ||
		given.Signature == "" {
		t.Errorf("blockers answer gave %+v", given)
	}

	var got struct {
		State  string `json:"state"`
		Answer struct {
			Option     string `json:"option"`
			Level      string `json:"level"`
			AnsweredBy string `json:"answered_by"`
			Signature  string `json:"signature"`
		} `json:"answer"`
	}
	callTool(t.Context(), t, b.mcp, "wait_for_answer", map[string]any{"blocker_id": id, "timeout_seconds": 5}, &got)
	if got.State != "answered" || got.Answer.Option != "wait" || got.Answer.Level != "D" ||
		got.Answer.AnsweredBy != given.AnsweredBy || got.Answer.Signature != given.Signature {
		t.Errorf("the agent got %+v, want the answer the command line gave: %+v", got, given)
	}

	code, out, _ = dy(t, env, "blockers", "show", id)
	if code != 0 || !strings.Contains(out, "State     answered\n") || !strings.Contains(out, "Option    wait\n") {
		t.Errorf("blockers show after the answer: exit %d\n%s", code, out)
	}
	if code, out, _ := dy(t, env, "blockers", "list"); code != 0 || strings.Contains(out, id) {
		t.Errorf("blockers list, the open ones: exit %d, lists the answered blocker:\n%s", code, out)
	}
	if code, out, _ := dy(t, env, "blockers", "list", "--state", "answered"); code != 0 || !strings.Contains(out, id) {
		t.Errorf("blockers list --state answered: exit %d, does not list it:\n%s", code, out)
	}

	// The log, with the answer in it, is one sound chain, read while the
	// broker runs.
	code, out, errOut = dy(t, env, "log", "verify", "--sqlite", filepath.Join(b.data, "events.db"), "--customer", "local")
	if code != 0 || !strings.HasPrefix(out, "customer \"local\": sound, ") {
		t.Errorf("log verify: exit %d, %q, %s; want the local log sound", code, out, errOut)
	}
}

// callTool calls one MCP tool through a new `dispatchyard mcp` on sock,
// or on the broker of dispatchyard up when sock is empty, and decodes its structured result into out.
func callTool(ctx context.Context, t *testing.T, sock, name string, args map[string]any, out any) {
	t.Helper()
	command := []string{"mcp"}
	if sock != "" {
		command = append(command, "--socket", sock)
	}
	agent := exec.CommandContext(ctx, binary, command...)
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
	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil || res.IsError {
		t.Fatalf("%s = (%+v, %v)", name, res, err)
	}
	data, err := json.Marshal(res.StructuredContent)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, out); err != nil {
		t.Fatalf("%s's result %s: %v", name, data, err)
	}
	if err := cs.Close(); err != nil {
		t.Errorf("close the session: %v", err)
	}
	if err := agent.Wait(); err != nil {
		t.Errorf("dispatchyard mcp: %v", err)
	}
}

// TestE2ECLICustomersLocal checks that a local broker's owner, its
// operator, lists its one customer and may not create another.
func TestE2ECLICustomersLocal(t *testing.T) {
	b := startLocalBroker(t)
	env := append(localEnv(t), "DISPATCHYARD_SOCKET="+b.admin)
	code, out, errOut := dy(t, env, "customers", "create", "globex")
	if code != 1 || out != "" || !strings.Contains(errOut, "the broker refused") {
		t.Errorf("customers create over the local socket: exit %d, %q, %q; want a refusal", code, out, errOut)
	}
	code, out, errOut = dy(t, env, "customers", "list")
	if code != 0 || !strings.Contains(out, "local  settings") || strings.Contains(out, "globex") {
		t.Errorf("customers list over the local socket: exit %d, %q, %q; want local alone", code, out, errOut)
	}
}
