//go:build integration

package cli

import (
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/server"
	"github.com/marcelomatao/dispatchyard/internal/store/memory"
)

// A cluster's broker counts its requests by route and says that it leads, on
// a page of its own that its https address does not serve.
func TestIntegrationAClustersBrokerServesItsMetrics(t *testing.T) {
	addr := freeLoopback(t)
	c := startTestClusterWith(t, server.AgentSessions{Store: memory.New()}, server.Checkpoints{}, func(cfg *server.ClusterConfig) { cfg.Metrics = addr })
	t.Cleanup(c.stop)
	get := func(client *http.Client, url string) (int, string) {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url, http.NoBody)
		if err != nil {
			t.Fatal(err)
		}
		res, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = res.Body.Close() }()
		b, _ := io.ReadAll(res.Body)
		return res.StatusCode, string(b)
	}
	https := strings.TrimSuffix(c.resource, "/mcp")
	if code, _ := get(c.client, https+"/v1/health"); code != http.StatusOK {
		t.Errorf("health answered %d", code)
	}
	if _, page := get(c.client, https+"/metrics"); strings.Contains(page, "dispatchyard_") {
		t.Error("the https address serves the metrics")
	}
	want := []string{
		"dispatchyard_leading 1\n",
		`dispatchyard_requests_total{code="200",method="GET /v1/",transport="http"} 1`,
		`dispatchyard_requests_total{code="OK",method="/dispatchyard.admin.v1.AdminService/Health",transport="grpc"} 1`,
	}
	page := ""
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		_, page = get(http.DefaultClient, "http://"+addr+"/metrics")
		missing := 0
		for _, w := range want {
			if !strings.Contains(page, w) {
				missing++
			}
		}
		if missing == 0 {
			return
		}
	}
	t.Errorf("the page lacks some of %q:\n%s", want, page)
}
