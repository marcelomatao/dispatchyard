//go:build integration

package cli

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// A local broker that was started with a customer's name records under it,
// and commands over its socket are about that customer without being told.
func TestIntegrationANamedLocalCustomer(t *testing.T) {
	dir, err := os.MkdirTemp("", "dy") // a socket's path must be short
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "s", "admin.sock")
	ctx, cancel := context.WithCancel(t.Context())
	var stderr safeBuffer
	done := make(chan int, 1)
	go func() {
		done <- Run(ctx, []string{"server", "--data-dir", filepath.Join(dir, "data"), "--customer", "shop", "--socket", sock,
			"--mcp-socket", filepath.Join(dir, "s", "mcp.sock"), "--grpc-addr", "127.0.0.1:0", "--http-addr", "127.0.0.1:0", "--metrics-addr", ""}, "dev", &stderr, &stderr)
	}()
	defer func() {
		cancel()
		if code := <-done; code != 0 {
			t.Errorf("the server ended with %d: %s", code, stderr.String())
		}
	}()
	var code int
	var out, errOut string
	for range 100 {
		if code, out, errOut = runCLI(t, "customers", "list", "--socket", sock); code == 0 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if code != 0 || !strings.Contains(out, "shop") || strings.Contains(out, "local") {
		t.Fatalf("customers list: exit %d, %s%s\n%s", code, out, errOut, stderr.String())
	}
	if code, out, errOut := runCLI(t, "agents", "list", "--socket", sock); code != 0 {
		t.Errorf("agents list: exit %d, %s%s", code, out, errOut)
	}
}

// safeBuffer is a bytes.Buffer that a running server writes to.
type safeBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *safeBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}

func (b *safeBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.String()
}
