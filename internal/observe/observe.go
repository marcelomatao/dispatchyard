// Package observe records what a broker does for its operators: structured
// log lines with secrets masked, Prometheus metrics and OpenTelemetry traces.
// The transports use it to record each request once, as a span, a log line
// and a count.
package observe

import (
	"context"
	"io"
	"log/slog"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/noop"

	"github.com/marcelomatao/dispatchyard/internal/mask"
)

// scope names this package's spans for OpenTelemetry.
const scope = "github.com/marcelomatao/dispatchyard/internal/observe"

// NewLogger returns a logger that writes one JSON object per line to w, with
// every secret the mask package finds replaced before it is written. A nil
// opts means the slog defaults (level Info).
func NewLogger(w io.Writer, opts *slog.HandlerOptions) *slog.Logger {
	return slog.New(mask.NewHandler(slog.NewJSONHandler(w, opts)))
}

// Options configure NewRequests.
type Options struct {
	// Logger receives one line per request. Nil discards them.
	Logger *slog.Logger
	// TracerProvider makes the request spans. Nil makes none.
	TracerProvider trace.TracerProvider
	// Registerer receives the request metrics. Nil counts nothing.
	Registerer prometheus.Registerer
}

// Requests records requests. A nil *Requests records nothing.
type Requests struct {
	log     *slog.Logger
	tracer  trace.Tracer
	metrics *metrics
	now     func() time.Time
}

// NewRequests returns a request recorder. It fails when the request metrics
// cannot be registered, as when opts.Registerer already holds them.
func NewRequests(opts Options) (*Requests, error) {
	r := &Requests{log: opts.Logger, now: time.Now}
	if opts.Registerer != nil {
		m, err := newMetrics(opts.Registerer)
		if err != nil {
			return nil, err
		}
		r.metrics = m
	}
	if r.log == nil {
		r.log = slog.New(slog.DiscardHandler)
	}
	tp := opts.TracerProvider
	if tp == nil {
		tp = noop.NewTracerProvider()
	}
	r.tracer = tp.Tracer(scope)
	return r, nil
}

// Request is one request being recorded. A nil *Request records nothing.
type Request struct {
	requests  *Requests
	span      trace.Span
	transport string
	start     time.Time
}

// Start starts recording a request on transport ("grpc" or "http"). Its span
// is a server span named name, a child of any span in ctx; the returned
// context carries it.
func (r *Requests) Start(ctx context.Context, transport, name string) (context.Context, *Request) {
	if r == nil {
		return ctx, nil
	}
	ctx, span := r.tracer.Start(ctx, name,
		trace.WithSpanKind(trace.SpanKindServer),
		trace.WithAttributes(attribute.String("dispatchyard.transport", transport)))
	return ctx, &Request{requests: r, span: span, transport: transport, start: r.now()}
}

// End finishes the request; ctx is the context Start returned. method is
// what was called (a gRPC method or an HTTP route, never a raw path, since it
// labels metrics), code its result, and err,
// when the request failed, why. The span is renamed to method and marked as
// an error without err's text, since spans are not masked; the log line
// holds err masked.
func (q *Request) End(ctx context.Context, method, code string, err error) {
	if q == nil {
		return
	}
	r := q.requests
	elapsed := r.now().Sub(q.start)
	q.span.SetName(method)
	q.span.SetAttributes(
		attribute.String("dispatchyard.method", method),
		attribute.String("dispatchyard.code", code))
	if err != nil {
		q.span.SetStatus(codes.Error, code)
	}
	q.span.End()
	r.metrics.observe(q.transport, method, code, elapsed)

	attrs := []slog.Attr{
		slog.String("transport", q.transport),
		slog.String("method", method),
		slog.String("code", code),
		slog.Float64("duration_seconds", elapsed.Seconds()),
	}
	if sc := q.span.SpanContext(); sc.IsValid() {
		attrs = append(attrs, slog.String("trace_id", sc.TraceID().String()),
			slog.String("span_id", sc.SpanID().String()))
	}
	level := slog.LevelInfo
	if err != nil {
		level = slog.LevelWarn
		attrs = append(attrs, slog.String("error", err.Error()))
	}
	r.log.LogAttrs(ctx, level, "request", attrs...)
}
