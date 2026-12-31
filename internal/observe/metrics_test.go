package observe

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
)

// scrape reads the metrics page that MetricsHandler serves for reg.
func scrape(t *testing.T, reg *prometheus.Registry) string {
	t.Helper()
	srv := httptest.NewServer(MetricsHandler(reg))
	defer srv.Close()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("metrics page: %d %s", resp.StatusCode, body)
	}
	return string(body)
}

// Each request counts once by transport, method and code, and its duration
// lands in the histogram.
func TestRequestCountsMetrics(t *testing.T) {
	f := newFixture(t)
	for _, code := range []string{"OK", "OK", "Unauthenticated"} {
		ctx, req := f.requests.Start(t.Context(), "grpc", "/svc/Health")
		var err error
		if code != "OK" {
			err = errors.New("sign-in required")
		}
		req.End(ctx, "/svc/Health", code, err)
	}
	page := scrape(t, f.reg)
	for _, want := range []string{
		`dispatchyard_requests_total{code="OK",method="/svc/Health",transport="grpc"} 2`,
		`dispatchyard_requests_total{code="Unauthenticated",method="/svc/Health",transport="grpc"} 1`,
		`dispatchyard_request_duration_seconds_count{code="OK",method="/svc/Health",transport="grpc"} 2`,
		`dispatchyard_request_duration_seconds_sum{code="OK",method="/svc/Health",transport="grpc"} 0.5`,
	} {
		if !strings.Contains(page, want+"\n") {
			t.Errorf("the metrics page lacks %s:\n%s", want, page)
		}
	}
}

// The registry from NewRegistry also reports the Go runtime and the process.
func TestNewRegistryHasRuntimeMetrics(t *testing.T) {
	page := scrape(t, NewRegistry())
	for _, want := range []string{"go_goroutines ", "process_start_time_seconds "} {
		if !strings.Contains(page, want) {
			t.Errorf("the metrics page lacks %s", want)
		}
	}
}

// Registering the request metrics twice on one registry is an error, not a
// panic.
func TestNewRequestsRegisterTwice(t *testing.T) {
	reg := prometheus.NewRegistry()
	if _, err := NewRequests(Options{Registerer: reg}); err != nil {
		t.Fatal(err)
	}
	if _, err := NewRequests(Options{Registerer: reg}); err == nil {
		t.Error("NewRequests registered the same metrics twice")
	}
}

// Without a registerer, requests are still traced and logged.
func TestNewRequestsWithoutMetrics(t *testing.T) {
	r, err := NewRequests(Options{})
	if err != nil {
		t.Fatal(err)
	}
	ctx, req := r.Start(t.Context(), "http", "GET")
	req.End(ctx, "GET /v1/health", "200", nil)
}

// Checkpoints taken and checkpoints that failed are counted apart, and the
// failures start at zero, so an alert can tell none from no data.
func TestCheckpointMetrics(t *testing.T) {
	reg := prometheus.NewRegistry()
	c, err := NewCheckpoints(reg)
	if err != nil {
		t.Fatal(err)
	}
	if page := scrape(t, reg); !strings.Contains(page, "dispatchyard_checkpoint_errors_total 0\n") {
		t.Errorf("the metrics page lacks the failures at zero:\n%s", page)
	}
	c.Taken()
	c.Taken()
	c.Failed()
	page := scrape(t, reg)
	for _, want := range []string{"dispatchyard_checkpoints_total 2", "dispatchyard_checkpoint_errors_total 1"} {
		if !strings.Contains(page, want+"\n") {
			t.Errorf("the metrics page lacks %s:\n%s", want, page)
		}
	}
	if _, err := NewCheckpoints(reg); err == nil {
		t.Error("registering the checkpoint metrics twice: no error")
	}
	var none *Checkpoints
	none.Taken() // a nil *Checkpoints counts nothing, and does not panic
	none.Failed()
}

// The page says whether this broker leads, from the start.
func TestLeadingMetric(t *testing.T) {
	reg := prometheus.NewRegistry()
	set, err := NewLeading(reg)
	if err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct {
		do   func()
		want string
	}{{func() {}, "dispatchyard_leading 0\n"}, {func() { set(true) }, "dispatchyard_leading 1\n"}, {func() { set(false) }, "dispatchyard_leading 0\n"}} {
		step.do()
		if page := scrape(t, reg); !strings.Contains(page, step.want) {
			t.Errorf("the metrics page lacks %q:\n%s", step.want, page)
		}
	}
	if _, err := NewLeading(reg); err == nil {
		t.Error("registering the leader metric twice: no error")
	}
}
