package server

import (
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"testing"
)

// The metrics page is served on its own port while the broker runs; with no
// port nothing is counted, and what would be is harmless.
func TestClusterMetrics(t *testing.T) {
	log := slog.New(slog.DiscardHandler)
	none, err := startClusterMetrics(t.Context(), "", log)
	if err != nil {
		t.Fatal(err)
	}
	none.leading(true)
	none.stop()

	var lc net.ListenConfig
	free, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := free.Addr().String()
	if _, err := startClusterMetrics(t.Context(), addr, log); err == nil {
		t.Error("a port in use: no error")
	}
	_ = free.Close()
	m, err := startClusterMetrics(t.Context(), addr, log)
	if err != nil {
		t.Fatal(err)
	}
	m.leading(true)
	get := func(path string) (*http.Response, error) {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+addr+path, http.NoBody)
		if err != nil {
			t.Fatal(err)
		}
		return http.DefaultClient.Do(req)
	}
	res, err := get("/metrics")
	if err != nil {
		t.Fatal(err)
	}
	page, _ := io.ReadAll(res.Body)
	_ = res.Body.Close()
	for _, want := range []string{"dispatchyard_leading 1", "dispatchyard_checkpoint_errors_total 0", "go_goroutines"} {
		if !strings.Contains(string(page), want) {
			t.Errorf("the page lacks %s", want)
		}
	}
	m.stop()
	if res, err := get("/metrics"); err == nil {
		_ = res.Body.Close()
		t.Error("the page is served after the stop")
	}
}
