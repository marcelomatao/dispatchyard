//go:build e2e

package e2e

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"
)

// logLine is one JSON log line the server writes to stderr.
type logLine struct {
	Msg      string `json:"msg"`
	HTTPAddr string `json:"http_addr"`
}

// TestE2EServerHealth starts `dispatchyard server` on free loopback ports,
// reads the JSON health endpoint, and stops it with SIGTERM.
func TestE2EServerHealth(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary, "server",
		"--grpc-addr", "127.0.0.1:0", "--http-addr", "127.0.0.1:0")
	stderr, err := cmd.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}

	// Read the log as it comes: the listening line, then the rest.
	listening := make(chan string, 1)
	var logged strings.Builder
	logDone := make(chan struct{})
	go func() {
		defer close(logDone)
		scan := bufio.NewScanner(stderr)
		for scan.Scan() {
			logged.WriteString(scan.Text() + "\n")
			var line logLine
			if json.Unmarshal(scan.Bytes(), &line) == nil && line.Msg == "listening" {
				listening <- line.HTTPAddr
			}
		}
	}()

	var addr string
	select {
	case addr = <-listening:
	case <-logDone:
		_ = cmd.Wait()
		t.Fatalf("the server exited before listening:\n%s", logged.String())
	case <-ctx.Done():
		t.Fatal("the server did not start listening in time")
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+addr+"/v1/health", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"STATUS_SERVING"`) {
		t.Errorf("GET /v1/health = %d %s, want 200 STATUS_SERVING", resp.StatusCode, body)
	}

	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	<-logDone
	if err := cmd.Wait(); err != nil {
		t.Fatalf("the server exited with %v after SIGTERM, want 0:\n%s", err, logged.String())
	}
	if !strings.Contains(logged.String(), `"msg":"stopped"`) {
		t.Errorf("the log does not say the server stopped:\n%s", logged.String())
	}
}
