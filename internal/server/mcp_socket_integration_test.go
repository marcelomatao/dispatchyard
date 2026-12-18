//go:build integration

package server

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/marcelomatao/dispatchyard/internal/transport/mcp/mcptest"
)

// unixClient returns an HTTP client whose every connection goes to the
// socket at path, whatever the URL's host.
func unixClient(path string) *http.Client {
	return &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", path)
		},
	}}
}

// startMCPSocket runs a local-mode server that serves MCP on a socket in
// dir/run, logging to logged, and stops it when the test ends.
func startMCPSocket(t *testing.T, dir string, logged io.Writer) string {
	t.Helper()
	sock := filepath.Join(dir, "run", "mcp.sock")
	ctx, cancel := context.WithCancel(t.Context())
	ready := make(chan Addrs, 1)
	result := make(chan error, 1)
	go func() {
		result <- Run(ctx, Config{
			GRPCAddr: "127.0.0.1:0", HTTPAddr: "127.0.0.1:0", MCPSocketPath: sock,
			Authenticator: refuseAll{}, Version: "test",
			Logger: slog.New(slog.NewJSONHandler(logged, nil)),
			Ready:  func(a Addrs) { ready <- a },
		})
	}()
	select {
	case a := <-ready:
		if a.MCPSocket != sock {
			t.Errorf("Addrs.MCPSocket = %q, want %q", a.MCPSocket, sock)
		}
	case err := <-result:
		t.Fatalf("Run returned before ready: %v", err)
	}
	t.Cleanup(func() {
		cancel()
		if err := <-result; err != nil {
			t.Errorf("Run: %v", err)
		}
		if _, err := os.Lstat(sock); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("the MCP socket is still there after stop: %v", err)
		}
	})
	return sock
}

// An MCP client of the owner lists the six tools over the socket, and a
// session it leaves open does not hold up the stop.
func TestIntegrationMCPOverSocket(t *testing.T) {
	// Cleanups run last first: the server stops with the session open.
	var cs *mcp.ClientSession
	t.Cleanup(func() {
		if cs != nil {
			_ = cs.Close()
		}
	})
	sock := startMCPSocket(t, t.TempDir(), io.Discard)
	var err error
	cs, err = mcp.NewClient(&mcp.Implementation{Name: "test-agent", Version: "test"}, nil).
		Connect(t.Context(), &mcp.StreamableClientTransport{
			Endpoint: "http://localhost/mcp", HTTPClient: unixClient(sock),
		}, nil)
	if err != nil {
		t.Fatal(err)
	}
	mcptest.CheckTools(t, cs)
}

// A request whose Host is not this machine, as a browser sends after DNS
// rebinding, is refused.
func TestIntegrationMCPSocketRefusesAForeignHost(t *testing.T) {
	var logged syncBuffer
	sock := startMCPSocket(t, t.TempDir(), &logged)
	for host, want := range map[string]int{"evil.example": http.StatusForbidden, "localhost": http.StatusOK} {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://localhost/mcp",
			strings.NewReader(initializeBody))
		if err != nil {
			t.Fatal(err)
		}
		req.Host = host
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		client := unixClient(sock)
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		client.CloseIdleConnections()
		if resp.StatusCode != want {
			t.Errorf("Host %s: status %d, want %d", host, resp.StatusCode, want)
		}
	}
	if !strings.Contains(logged.String(), "Host is not this machine") {
		t.Errorf("the refusal is not logged:\n%s", logged.String())
	}
}

// initializeBody is an MCP initialize request.
const initializeBody = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{` +
	`"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"t","version":"1"}}}`

// mcpHelperEnv names the socket the second user's client posts to. When it
// is set, the test binary runs as that client instead of the tests.
const mcpHelperEnv = "DISPATCHYARD_TEST_MCP_HELPER_SOCKET"

const mcpHelperPrefix = "MCP-HELPER "

// mcpHelperResult is what the second user's client saw.
type mcpHelperResult struct {
	UID    int    `json:"uid"`
	Err    string `json:"err,omitempty"`
	Status int    `json:"status,omitempty"`
}

// TestIntegrationMCPSocketHelper is the second user's client: it sends an
// initialize request to the socket in mcpHelperEnv and prints what came
// back. It runs only in the process TestIntegrationMCPSocketRefusesAnotherUser
// starts.
func TestIntegrationMCPSocketHelper(t *testing.T) {
	sock := os.Getenv(mcpHelperEnv)
	if sock == "" {
		t.Skip("the second user's client, run by TestIntegrationMCPSocketRefusesAnotherUser")
	}
	res := mcpHelperResult{UID: os.Getuid()}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://localhost/mcp", strings.NewReader(initializeBody))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	resp, err := unixClient(sock).Do(req)
	if err != nil {
		res.Err = err.Error()
	} else {
		res.Status = resp.StatusCode
		_ = resp.Body.Close()
	}
	out, err := json.Marshal(res)
	if err != nil {
		t.Fatal(err)
	}
	fmt.Println(mcpHelperPrefix + string(out))
}

// Another account on the machine gets nothing from the MCP socket: its
// directory keeps it out, and with the directory and socket opened to
// everyone, the peer check closes the connection before any HTTP is
// served.
func TestIntegrationMCPSocketRefusesAnotherUser(t *testing.T) {
	asSecondUser := secondUserCommand(t)
	// The second user must reach the binary and the socket's directory.
	base, err := os.MkdirTemp("/tmp", "dy-mcp-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(base) })
	if err := os.Chmod(base, 0o755); err != nil {
		t.Fatal(err)
	}
	bin := copyTestBinary(t, filepath.Join(base, "server.test"))
	var logged syncBuffer
	sock := startMCPSocket(t, base, &logged)

	asNobody := func(t *testing.T) mcpHelperResult {
		t.Helper()
		cmd := asSecondUser(t, bin, mcpHelperEnv+"="+sock,
			"-test.run=^TestIntegrationMCPSocketHelper$", "-test.count=1")
		cmd.Dir = base
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("the helper process failed: %v\n%s", err, out)
		}
		scan := bufio.NewScanner(bytes.NewReader(out))
		for scan.Scan() {
			if line, ok := strings.CutPrefix(scan.Text(), mcpHelperPrefix); ok {
				var res mcpHelperResult
				if err := json.Unmarshal([]byte(line), &res); err != nil {
					t.Fatal(err)
				}
				if res.UID == os.Geteuid() {
					t.Fatalf("the helper ran as uid %d, the owner's", res.UID)
				}
				return res
			}
		}
		t.Fatalf("the helper printed no result:\n%s", out)
		return mcpHelperResult{}
	}

	t.Run("the socket's directory keeps it out", func(t *testing.T) {
		res := asNobody(t)
		if res.Status != 0 || !strings.Contains(res.Err, "permission denied") {
			t.Errorf("the second user got status %d, error %q; want permission denied", res.Status, res.Err)
		}
	})
	t.Run("the peer check refuses it on an open socket", func(t *testing.T) {
		for _, p := range []string{filepath.Dir(sock), sock} {
			if err := os.Chmod(p, 0o777); err != nil {
				t.Fatal(err)
			}
		}
		res := asNobody(t)
		if res.Status != 0 || res.Err == "" {
			t.Errorf("the second user got status %d, error %q; want no answer at all", res.Status, res.Err)
		}
		want := `"msg":"refused a connection from another user","uid":` + strconv.Itoa(res.UID)
		if !strings.Contains(logged.String(), want) {
			t.Errorf("the log does not hold %s:\n%s", want, logged.String())
		}
	})
}

// copyTestBinary copies the running test binary to dst with mode 0755, so
// that another user can run it.
func copyTestBinary(t *testing.T, dst string) string {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst, b, 0o755); err != nil { //nolint:gosec // the other user must run it
		t.Fatal(err)
	}
	return dst
}

// secondUserCommand returns a function that builds the command running bin
// with args and the one environment variable env as another user, nobody:
// as root through the process credentials, otherwise through passwordless
// sudo, as GitHub's runners allow. It skips the test when neither works,
// and fails it in CI, where the second user is required.
func secondUserCommand(t *testing.T) func(t *testing.T, bin, env string, args ...string) *exec.Cmd {
	t.Helper()
	const nobody = 65534
	switch {
	case os.Geteuid() == 0:
		return func(t *testing.T, bin, env string, args ...string) *exec.Cmd {
			t.Helper()
			cmd := exec.CommandContext(t.Context(), bin, args...)
			cmd.Env = []string{env}
			cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: nobody, Gid: nobody}}
			return cmd
		}
	case exec.CommandContext(t.Context(), "sudo", "-n", "true").Run() == nil:
		return func(t *testing.T, bin, env string, args ...string) *exec.Cmd {
			t.Helper()
			return exec.CommandContext(t.Context(), "sudo",
				append([]string{"-n", "-u", "nobody", "--", "/usr/bin/env", env, bin}, args...)...)
		}
	}
	const why = "needs a second user: run as root, or with passwordless sudo"
	if os.Getenv("CI") == "true" {
		t.Fatal(why)
	}
	t.Skip(why)
	return nil
}
