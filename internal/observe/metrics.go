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

// NewLeading registers a gauge on reg that is 1 while this broker is the one
// that schedules, and returns what sets it. Across a cluster its sum is one.
func NewLeading(reg prometheus.Registerer) (set func(leading bool), _ error) {
	g := prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "dispatchyard_leading",
		Help: "1 while this broker is the one of its cluster that schedules and takes the checkpoints, else 0.",
	})
	if err := reg.Register(g); err != nil {
		return nil, fmt.Errorf("register the leader metric: %w", err)
	}
	return func(leading bool) {
		if leading {
			g.Set(1)
		} else {
			g.Set(0)
		}
	}, nil
}

// Checkpoints counts the signed checkpoints a broker takes of its logs, and
// those it could not take. A nil *Checkpoints counts nothing.
type Checkpoints struct {
	taken, failed prometheus.Counter
}

// NewCheckpoints registers the checkpoint metrics on reg.
func NewCheckpoints(reg prometheus.Registerer) (*Checkpoints, error) {
	c := &Checkpoints{
		taken: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "dispatchyard_checkpoints_total",
			Help: "Signed checkpoints of customers' logs taken.",
		}),
		failed: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "dispatchyard_checkpoint_errors_total",
			Help: "Checkpoints of customers' logs that could not be taken or written; each is logged.",
		}),
	}
	for _, m := range []prometheus.Collector{c.taken, c.failed} {
		if err := reg.Register(m); err != nil {
			return nil, fmt.Errorf("register checkpoint metrics: %w", err)
		}
	}
	return c, nil
}

// Taken counts one checkpoint taken.
func (c *Checkpoints) Taken() {
	if c != nil {
		c.taken.Inc()
	}
}

// Failed counts one checkpoint that could not be taken.
func (c *Checkpoints) Failed() {
	if c != nil {
		c.failed.Inc()
	}
}
