package observe

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
)

// A fake key in the shape the mask package knows; not a real key.
const fakeKey = "ghp_FAKEFAKEFAKEFAKEFAKEFAKEFAKEFAKE0000"

type fixture struct {
	requests *Requests
	spans    *tracetest.InMemoryExporter
	tp       *sdktrace.TracerProvider
	log      *bytes.Buffer
	reg      *prometheus.Registry
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{
		spans: tracetest.NewInMemoryExporter(),
		log:   &bytes.Buffer{},
		reg:   prometheus.NewRegistry(),
	}
	f.tp = sdktrace.NewTracerProvider(sdktrace.WithSyncer(f.spans))
	t.Cleanup(func() { _ = f.tp.Shutdown(context.Background()) })
	r, err := NewRequests(Options{
		Logger: NewLogger(f.log, nil), TracerProvider: f.tp, Registerer: f.reg,
	})
	if err != nil {
		t.Fatal(err)
	}
	clock := time.Unix(1000, 0)
	r.now = func() time.Time { clock = clock.Add(250 * time.Millisecond); return clock }
	f.requests = r
	return f
}

// logLines parses the JSON lines written so far.
func (f *fixture) logLines(t *testing.T) []map[string]any {
	t.Helper()
	var lines []map[string]any
	for _, raw := range strings.Split(strings.TrimSpace(f.log.String()), "\n") {
		var line map[string]any
		if err := json.Unmarshal([]byte(raw), &line); err != nil {
			t.Fatalf("log line %q is not JSON: %v", raw, err)
		}
		lines = append(lines, line)
	}
	return lines
}

func TestRequestRecordsSpanAndLog(t *testing.T) {
	f := newFixture(t)
	ctx, req := f.requests.Start(t.Context(), "grpc", "/svc/Health")
	req.End(ctx, "/svc/Health", "OK", nil)

	spans := f.spans.GetSpans()
	if len(spans) != 1 {
		t.Fatalf("%d spans, want 1", len(spans))
	}
	span := spans[0]
	if span.Name != "/svc/Health" || span.SpanKind != trace.SpanKindServer {
		t.Errorf("span %q kind %v, want /svc/Health, server", span.Name, span.SpanKind)
	}
	if span.Status.Code == codes.Error {
		t.Errorf("span status %v, want not an error", span.Status)
	}

	lines := f.logLines(t)
	if len(lines) != 1 {
		t.Fatalf("%d log lines, want 1: %s", len(lines), f.log)
	}
	line := lines[0]
	want := map[string]any{
		"msg": "request", "transport": "grpc", "method": "/svc/Health", "code": "OK",
		"duration_seconds": 0.25, "trace_id": span.SpanContext.TraceID().String(),
	}
	for k, v := range want {
		if line[k] != v {
			t.Errorf("log %s = %v, want %v", k, line[k], v)
		}
	}
	if _, ok := line["error"]; ok {
		t.Errorf("a successful request logged an error: %v", line)
	}
}

// A failed request marks its span as an error without the error's text,
// and logs the text masked.
func TestRequestFailureIsMasked(t *testing.T) {
	f := newFixture(t)
	ctx, req := f.requests.Start(t.Context(), "grpc", "/svc/Health")
	req.End(ctx, "/svc/Health", "Unauthenticated", errors.New("refused token "+fakeKey))

	span := f.spans.GetSpans()[0]
	if span.Status.Code != codes.Error || strings.Contains(span.Status.Description, "FAKE") {
		t.Errorf("span status %+v, want an error that does not hold the error text", span.Status)
	}
	if strings.Contains(f.log.String(), "FAKEFAKE") {
		t.Errorf("the log holds the secret: %s", f.log)
	}
	if line := f.logLines(t)[0]; !strings.Contains(line["error"].(string), "refused token") {
		t.Errorf("log error %v, want the masked error", line["error"])
	}
}

// A request started under a span joins its trace.
func TestRequestJoinsParentTrace(t *testing.T) {
	f := newFixture(t)
	ctx, parent := f.tp.Tracer("test").Start(t.Context(), "parent")
	ctx, req := f.requests.Start(ctx, "grpc", "/svc/Version")
	if got := trace.SpanContextFromContext(ctx).TraceID(); got != parent.SpanContext().TraceID() {
		t.Errorf("request trace %v, want the parent's %v", got, parent.SpanContext().TraceID())
	}
	req.End(ctx, "/svc/Version", "OK", nil)
	parent.End()
}

func TestNilRequestsRecordsNothing(t *testing.T) {
	var r *Requests
	ctx, req := r.Start(t.Context(), "grpc", "/svc/Health")
	if ctx != t.Context() {
		t.Error("a nil Requests changed the context")
	}
	req.End(ctx, "/svc/Health", "OK", nil) // must not panic
}

func TestNewLoggerMasks(t *testing.T) {
	var buf bytes.Buffer
	NewLogger(&buf, nil).Info("connecting", "url", "https://user:"+fakeKey+"@example.invalid/")
	if strings.Contains(buf.String(), "FAKEFAKE") {
		t.Errorf("the log holds the secret: %s", buf.String())
	}
	var line map[string]any
	if err := json.Unmarshal(buf.Bytes(), &line); err != nil || line["msg"] != "connecting" {
		t.Errorf("log %q is not a JSON line for the message: %v", buf.String(), err)
	}
}
