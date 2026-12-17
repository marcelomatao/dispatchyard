//go:build integration

package local

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// helperEnv names the socket the helper process connects to. When it is set,
// the test binary runs as the second user's client instead of the tests.
const helperEnv = "DISPATCHYARD_TEST_PEER_HELPER_SOCKET"

// nobody is the uid and gid the second user runs as when the test is root.
const nobody = 65534

// helperResult is what the second user's client saw, printed as one line
// after helperPrefix.
type helperResult struct {
	UID     int    `json:"uid"`
	DialErr string `json:"dial_err,omitempty"`
	Read    string `json:"read"`
}

const helperPrefix = "PEER-HELPER "

// TestIntegrationPeerHelper is the second user's client: it connects to the
// socket in helperEnv and prints what it could read. It runs only in a
// helper process that TestIntegrationAnotherUserIsRefused starts.
func TestIntegrationPeerHelper(t *testing.T) {
	sock := os.Getenv(helperEnv)
	if sock == "" {
		t.Skip("the second user's client, run by TestIntegrationAnotherUserIsRefused")
	}
	res := helperResult{UID: os.Getuid()}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	var d net.Dialer
	c, err := d.DialContext(ctx, "unix", sock)
	if err != nil {
		res.DialErr = err.Error()
	} else {
		defer c.Close()
		_ = c.SetReadDeadline(time.Now().Add(10 * time.Second))
		b, _ := io.ReadAll(io.LimitReader(c, 64))
		res.Read = string(b)
	}
	out, err := json.Marshal(res)
	if err != nil {
		t.Fatal(err)
	}
	fmt.Println(helperPrefix + string(out))
}

// Another account on the same machine cannot connect: the socket's
// directory keeps it out, and when the directory and socket are opened up to
// everyone, the peer check still closes its connection before anything is
// served. The owner's own connection is accepted throughout.
func TestIntegrationAnotherUserIsRefused(t *testing.T) {
	asOther := secondUser(t)

	// The second user must reach the directories and run the binary, so they
	// live under /tmp with mode 0755, not in the test's private temp dir.
	base, err := os.MkdirTemp("/tmp", "dy-peer-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(base) })
	if err := os.Chmod(base, 0o755); err != nil {
		t.Fatal(err)
	}
	bin := copyTestBinary(t, filepath.Join(base, "peer.test"))

	sock := filepath.Join(base, "run", "dy.sock")
	var logged lockedBuffer
	l, err := Listen(t.Context(), sock, Options{Logger: slog.New(slog.NewJSONHandler(&logged, nil))})
	if err != nil {
		t.Fatal(err)
	}
	stop := serveHello(t, l)
	defer stop()

	ownerReads := func(t *testing.T) {
		t.Helper()
		c, err := dial(t, sock)
		if err != nil {
			t.Fatalf("the owner cannot connect: %v", err)
		}
		defer c.Close()
		if got := readAll(t, c); got != "hello" {
			t.Errorf("the owner read %q, want hello", got)
		}
	}

	t.Run("owner is accepted", ownerReads)

	t.Run("second user cannot open the socket", func(t *testing.T) {
		res := asOther(t, bin, sock)
		if res.UID == os.Geteuid() {
			t.Fatalf("the helper ran as uid %d, the owner's", res.UID)
		}
		if !strings.Contains(res.DialErr, "permission denied") {
			t.Errorf("the second user's dial = %q, want permission denied", res.DialErr)
		}
		if res.Read != "" {
			t.Errorf("the second user read %q", res.Read)
		}
		if s := logged.String(); s != "" {
			t.Errorf("the server logged a connection it should never have seen:\n%s", s)
		}
	})

	t.Run("peer check refuses the second user on an open socket", func(t *testing.T) {
		// The test-only hook: the owner opens the directory and the socket
		// to everyone, so only the peer check stands in the way.
		for _, p := range []string{filepath.Dir(sock), sock} {
			if err := os.Chmod(p, 0o777); err != nil {
				t.Fatal(err)
			}
		}
		res := asOther(t, bin, sock)
		if res.DialErr != "" {
			t.Fatalf("the second user could not connect to the open socket: %s", res.DialErr)
		}
		if res.Read != "" {
			t.Errorf("the second user read %q, want nothing served", res.Read)
		}
		want := `"msg":"refused a connection from another user","uid":` + strconv.Itoa(res.UID)
		if s := logged.String(); !strings.Contains(s, want) {
			t.Errorf("the log does not hold the refusal %s:\n%s", want, s)
		}
	})

	t.Run("owner is still accepted", ownerReads)
}

// secondUser returns a function that runs the helper client as another
// user, or skips the test when no other user can be had: as root it runs as
// nobody through the process credentials, otherwise through passwordless
// sudo. In CI the second user is required.
func secondUser(t *testing.T) func(t *testing.T, bin, sock string) helperResult {
	t.Helper()
	args := []string{"-test.run=^TestIntegrationPeerHelper$", "-test.count=1"}
	switch {
	case os.Geteuid() == 0:
		return func(t *testing.T, bin, sock string) helperResult {
			t.Helper()
			cmd := exec.CommandContext(t.Context(), bin, args...)
			cmd.Env = []string{helperEnv + "=" + sock}
			cmd.Dir = filepath.Dir(bin)
			cmd.SysProcAttr = &syscall.SysProcAttr{
				Credential: &syscall.Credential{Uid: nobody, Gid: nobody},
			}
			return runHelper(t, cmd)
		}
	case exec.CommandContext(t.Context(), "sudo", "-n", "true").Run() == nil:
		return func(t *testing.T, bin, sock string) helperResult {
			t.Helper()
			cmd := exec.CommandContext(t.Context(), "sudo",
				append([]string{"-n", "-u", "nobody", "--", "/usr/bin/env", helperEnv + "=" + sock, bin}, args...)...)
			cmd.Dir = filepath.Dir(bin)
			return runHelper(t, cmd)
		}
	}
	const why = "needs a second user: run as root, or with passwordless sudo"
	if os.Getenv("CI") == "true" {
		t.Fatal(why)
	}
	t.Skip(why)
	return nil
}

// runHelper runs the helper process and returns the result it printed.
func runHelper(t *testing.T, cmd *exec.Cmd) helperResult {
	t.Helper()
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("the helper process failed: %v\n%s", err, out)
	}
	scan := bufio.NewScanner(bytes.NewReader(out))
	for scan.Scan() {
		line, ok := strings.CutPrefix(scan.Text(), helperPrefix)
		if !ok {
			continue
		}
		var res helperResult
		if err := json.Unmarshal([]byte(line), &res); err != nil {
			t.Fatal(err)
		}
		return res
	}
	t.Fatalf("the helper process printed no result:\n%s", out)
	return helperResult{}
}

// copyTestBinary copies the running test binary to dst with mode 0755, so
// that another user can run it.
func copyTestBinary(t *testing.T, dst string) string {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	src, err := os.Open(exe)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o755)
	if err != nil {
		t.Fatal(err)
	}
	_, err = io.Copy(out, src)
	if err = errors.Join(err, out.Close(), os.Chmod(dst, 0o755)); err != nil {
		t.Fatal(err)
	}
	return dst
}
