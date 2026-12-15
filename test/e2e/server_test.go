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
	Msg         string `json:"msg"`
	HTTPAddr    string `json:"http_addr"`
	MetricsAddr string `json:"metrics_addr"`
}

// TestE2EServerHealth starts `dispatchyard server` on free loopback ports,
// reads the JSON health endpoint, sees the request on the metrics page, and
// stops it with SIGTERM.
func TestE2EServerHealth(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary, "server",
		"--grpc-addr", "127.0.0.1:0", "--http-addr", "127.0.0.1:0", "--metrics-addr", "127.0.0.1:0")
	stderr, err := cmd.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}

	// Read the log as it comes: the listening line, then the rest.
	listening := make(chan logLine, 1)
	var logged strings.Builder
	logDone := make(chan struct{})
	go func() {
		defer close(logDone)
		scan := bufio.NewScanner(stderr)
		for scan.Scan() {
			logged.WriteString(scan.Text() + "\n")
			var line logLine
			if json.Unmarshal(scan.Bytes(), &line) == nil && line.Msg == "listening" {
				listening <- line
			}
		}
	}()

	var addrs logLine
	select {
	case addrs = <-listening:
	case <-logDone:
		_ = cmd.Wait()
		t.Fatalf("the server exited before listening:\n%s", logged.String())
	case <-ctx.Done():
		t.Fatal("the server did not start listening in time")
	}

	code, body := httpGet(ctx, t, "http://"+addrs.HTTPAddr+"/v1/health")
	if code != http.StatusOK || !strings.Contains(body, `"STATUS_SERVING"`) {
		t.Errorf("GET /v1/health = %d %s, want 200 STATUS_SERVING", code, body)
	}
	code, body = httpGet(ctx, t, "http://"+addrs.MetricsAddr+"/metrics")
	const counted = `dispatchyard_requests_total{code="200",method="GET /v1/health",transport="http"} 1`
	if code != http.StatusOK || !strings.Contains(body, counted) {
		t.Errorf("GET /metrics = %d, want 200 with %s:\n%s", code, counted, body)
	}

	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	<-logDone
	if err := cmd.Wait(); err != nil {
		t.Fatalf("the server exited with %v after SIGTERM, want 0:\n%s", err, logged.String())
	}
	if !strings.Contains(logged.String(), "no trace exporter configured") {
		t.Errorf("the log does not say spans are not exported:\n%s", logged.String())
	}
	if !strings.Contains(logged.String(), `"msg":"stopped"`) {
		t.Errorf("the log does not say the server stopped:\n%s", logged.String())
	}
}

// httpGet GETs url and returns the status and body.
func httpGet(ctx context.Context, t *testing.T, url string) (int, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, string(body)
}
