package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/marcelomatao/dispatchyard/internal/node"
)

// TestExecHelperProcess is dispatchyard exec in a process of its own, for
// the tests below; it does nothing in a plain test run.
func TestExecHelperProcess(t *testing.T) {
	if os.Getenv("DY_EXEC_HELPER") != "1" {
		return
	}
	var args []string
	if err := json.Unmarshal([]byte(os.Getenv("DY_EXEC_ARGS")), &args); err != nil {
		os.Exit(3)
	}
	os.Exit(Run(t.Context(), args, "dev", os.Stdout, os.Stderr))
}

// fakeAgent answers every cap request on a socket with answer, and keeps
// the leases asked for.
func fakeAgent(t *testing.T, answer node.CapAnswer) (string, func() []string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "node.sock")
	var lc net.ListenConfig
	ln, err := lc.Listen(t.Context(), "unix", path)
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var asked []string
	var wg sync.WaitGroup
	wg.Go(func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			var req node.CapRequest
			if json.NewDecoder(conn).Decode(&req) == nil {
				mu.Lock()
				if req.StartToken != "" {
					req.Lease += " token=" + req.StartToken
				}
				asked = append(asked, req.Lease)
				mu.Unlock()
				_ = json.NewEncoder(conn).Encode(answer)
			}
			_ = conn.Close()
		}
	})
	t.Cleanup(func() {
		_ = ln.Close()
		wg.Wait()
	})
	return path, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), asked...)
	}
}

// execInAProcess runs dispatchyard exec with args in a process of its own.
func execInAProcess(t *testing.T, args ...string) (string, int) {
	return execWithToken(t, "", args...)
}

// execWithToken runs dispatchyard exec with args in a process of its own,
// with startToken in DISPATCHYARD_START_TOKEN.
func execWithToken(t *testing.T, startToken string, args ...string) (string, int) {
	t.Helper()
	b, err := json.Marshal(append([]string{"exec"}, args...))
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestExecHelperProcess$") //nolint:gosec // the test binary
	cmd.Env = append(os.Environ(), "DY_EXEC_HELPER=1", "DY_EXEC_ARGS="+string(b), "DISPATCHYARD_START_TOKEN="+startToken)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err = cmd.Run()
	var exit *exec.ExitError
	switch {
	case err == nil:
		return out.String(), 0
	case errors.As(err, &exit):
		return out.String(), exit.ExitCode()
	}
	t.Fatal(err)
	return "", 0
}

// Once the node agent caps it, exec becomes the step; when the agent
// refuses, or is not there, nothing runs.
func TestExecRunsTheStepOnceCapped(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "ran")
	step := []string{"--", "/bin/sh", "-c", "echo capped-step; touch " + marker}

	socket, asked := fakeAgent(t, node.CapAnswer{MemoryBytes: 64 << 20})
	out, code := execInAProcess(t, append([]string{"--lease", "lse_1", "--socket", socket}, step...)...)
	if code != 0 || !strings.Contains(out, "capped-step") {
		t.Fatalf("exec: exit %d:\n%s", code, out)
	}
	if got := asked(); len(got) != 1 || got[0] != "lse_1" {
		t.Errorf("the agent was asked for %v", got)
	}
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}

	refused, _ := fakeAgent(t, node.CapAnswer{Error: "no such lease on this machine"})
	out, code = execInAProcess(t, append([]string{"--lease", "lse_2", "--socket", refused}, step...)...)
	if code != 1 || !strings.Contains(out, "no such lease") {
		t.Errorf("a refused cap: exit %d:\n%s", code, out)
	}
	out, code = execInAProcess(t, append([]string{"--lease", "lse_3", "--socket", filepath.Join(t.TempDir(), "none")}, step...)...)
	if code != 1 || !strings.Contains(out, "reach the node agent") {
		t.Errorf("no agent: exit %d:\n%s", code, out)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Error("the step ran without its cap")
	}
}

func TestExecUsageErrors(t *testing.T) {
	for name, c := range map[string]struct {
		args []string
		want int
	}{
		"no lease":   {[]string{"--", "true"}, 2},
		"no command": {[]string{"--lease", "lse_1"}, 2},
		"not found":  {[]string{"--lease", "lse_1", "--", "no-such-command-dy"}, 127},
	} {
		var stdout, stderr bytes.Buffer
		if got := Run(t.Context(), append([]string{"exec"}, c.args...), "dev", &stdout, &stderr); got != c.want {
			t.Errorf("%s: exit %d, want %d:\n%s", name, got, c.want, stderr.String())
		}
	}
}

// exec shows the node agent the lease's start token from its environment,
// and the step does not inherit it.
func TestExecShowsTheStartToken(t *testing.T) {
	socket, asked := fakeAgent(t, node.CapAnswer{MemoryBytes: 64 << 20})
	out, code := execWithToken(t, "lst_secret", "--lease", "lse_1", "--socket", socket, "--",
		"/bin/sh", "-c", `echo "token=[${DISPATCHYARD_START_TOKEN-unset}]"`)
	if code != 0 || !strings.Contains(out, "token=[unset]") {
		t.Fatalf("exec: exit %d, want the step without the token:\n%s", code, out)
	}
	if got := asked(); len(got) != 1 || got[0] != "lse_1 token=lst_secret" {
		t.Errorf("the agent was asked %v", got)
	}
}

// A model call's step does not inherit the start token either, with a key
// or without one.
func TestExecKeepsTheStartTokenFromAModelCall(t *testing.T) {
	socket := fakeBroker(t, fakeVault(t).URL)
	for _, id := range []string{"lse_ok", "lse_nokey"} {
		out, code := execWithToken(t, "lst_secret", "--lease", id, "--broker-socket", socket, "--", "env")
		if code != 0 || strings.Contains(out, "lst_secret") {
			t.Errorf("%s: exit %d, want the step without the token:\n%s", id, code, out)
		}
	}
}
