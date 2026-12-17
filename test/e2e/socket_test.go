//go:build e2e

package e2e

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	adminv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/admin/v1"
)

// TestE2EServerHealthOverSocket starts `dispatchyard server --socket`, calls
// the admin API's Health over the socket, checks the modes that keep other
// users out,
// and stops the server with SIGTERM, which removes the socket.
func TestE2EServerHealthOverSocket(t *testing.T) {
	// A socket path is limited to about a hundred bytes, so the directory is
	// a short one rather than the test's own temp dir.
	base, err := os.MkdirTemp("", "dy")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(base) })
	sock := filepath.Join(base, "run", "dy.sock")

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary, "server", "--socket", sock,
		"--grpc-addr", "127.0.0.1:0", "--http-addr", "127.0.0.1:0", "--metrics-addr", "")
	stderr, err := cmd.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}

	listening := make(chan string, 1)
	var logged strings.Builder
	logDone := make(chan struct{})
	go func() {
		defer close(logDone)
		scan := bufio.NewScanner(stderr)
		for scan.Scan() {
			logged.WriteString(scan.Text() + "\n")
			var line struct {
				Msg    string `json:"msg"`
				Socket string `json:"socket"`
			}
			if json.Unmarshal(scan.Bytes(), &line) == nil && line.Msg == "listening" {
				listening <- line.Socket
			}
		}
	}()

	select {
	case got := <-listening:
		if got != sock {
			t.Errorf("the listening line names socket %q, want %q", got, sock)
		}
	case <-logDone:
		_ = cmd.Wait()
		t.Fatalf("the server exited before listening:\n%s", logged.String())
	case <-ctx.Done():
		t.Fatal("the server did not start listening in time")
	}

	for path, want := range map[string]fs.FileMode{filepath.Dir(sock): fs.ModeDir | 0o700, sock: fs.ModeSocket | 0o600} {
		info, err := os.Lstat(path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode() != want {
			t.Errorf("%s has mode %v, want %v", path, info.Mode(), want)
		}
	}

	conn, err := grpc.NewClient("unix:"+sock, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	health, err := adminv1.NewAdminServiceClient(conn).Health(ctx, &adminv1.HealthRequest{})
	if err != nil || health.GetStatus() != adminv1.HealthResponse_STATUS_SERVING {
		t.Errorf("Health over the socket = (%v, %v), want SERVING", health, err)
	}
	_ = conn.Close()

	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	<-logDone
	if err := cmd.Wait(); err != nil {
		t.Fatalf("the server exited with %v after SIGTERM, want 0:\n%s", err, logged.String())
	}
	if _, err := os.Lstat(sock); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the socket is still there after stop: %v", err)
	}
}
