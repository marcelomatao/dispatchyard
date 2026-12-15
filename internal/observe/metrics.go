package observe

import (
	"fmt"
	"net/http"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

// scrapeTimeout bounds how long one scrape of the metrics page may gather.
const scrapeTimeout = 10 * time.Second

// requestLabels name what a request metric is split by. Every value is
// bounded: the transports pass a gRPC method or an HTTP route, never a raw
// path.
var requestLabels = []string{"transport", "method", "code"}

// metrics are the request metrics.
type metrics struct {
	total    *prometheus.CounterVec
	duration *prometheus.HistogramVec
}

// newMetrics registers the request metrics on reg.
func newMetrics(reg prometheus.Registerer) (*metrics, error) {
	m := &metrics{
		total: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "dispatchyard_requests_total",
			Help: "Requests answered, by transport, method and result code.",
		}, requestLabels),
		duration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "dispatchyard_request_duration_seconds",
			Help:    "How long requests took, by transport, method and result code.",
			Buckets: prometheus.DefBuckets,
		}, requestLabels),
	}
	for _, c := range []prometheus.Collector{m.total, m.duration} {
		if err := reg.Register(c); err != nil {
			return nil, fmt.Errorf("register request metrics: %w", err)
		}
	}
	return m, nil
}

// observe counts one request and its duration. A nil *metrics does nothing.
func (m *metrics) observe(transport, method, code string, elapsed time.Duration) {
	if m == nil {
		return
	}
	m.total.WithLabelValues(transport, method, code).Inc()
	m.duration.WithLabelValues(transport, method, code).Observe(elapsed.Seconds())
}

// NewRegistry returns a registry of its own, not Prometheus's global one,
// holding the Go runtime and process metrics. The request metrics join it
// when it is passed to NewRequests.
func NewRegistry() *prometheus.Registry {
	reg := prometheus.NewRegistry()
	reg.MustRegister(
		collectors.NewGoCollector(),
		collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}),
	)
	return reg
}

// MetricsHandler serves the metrics in g in Prometheus's text format.
func MetricsHandler(g prometheus.Gatherer) http.Handler {
	return promhttp.HandlerFor(g, promhttp.HandlerOpts{Timeout: scrapeTimeout})
}
