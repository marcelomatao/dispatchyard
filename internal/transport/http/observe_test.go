package httptransport

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/test/bufconn"

	adminv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/admin/v1"
	"github.com/marcelomatao/dispatchyard/internal/observe"
	grpctransport "github.com/marcelomatao/dispatchyard/internal/transport/grpc"
)

// A fake key in the shape the mask package knows; not a real key.
const fakeKey = "ghp_FAKEFAKEFAKEFAKEFAKEFAKEFAKEFAKE0000"

type observed struct {
	url   string
	spans *tracetest.InMemoryExporter
	log   *bytes.Buffer
}

// startObservedGateway serves admin behind the gRPC observe interceptor and
// puts an observed gateway in front of it, on a tracing connection, as the
// server does.
func startObservedGateway(t *testing.T, admin *fakeAdmin) *observed {
	t.Helper()
	o := &observed{spans: tracetest.NewInMemoryExporter(), log: &bytes.Buffer{}}
	tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(o.spans))
	t.Cleanup(func() { _ = tp.Shutdown(context.Background()) })
	rec, err := observe.NewRequests(observe.Options{
		Logger: observe.NewLogger(o.log, nil), TracerProvider: tp,
	})
	if err != nil {
		t.Fatal(err)
	}

	lis := bufconn.Listen(1 << 20)
	srv := grpc.NewServer(grpc.UnaryInterceptor(grpctransport.UnaryObserveInterceptor(rec)))
	adminv1.RegisterAdminServiceServer(srv, admin)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = srv.Serve(lis)
	}()
	t.Cleanup(func() { srv.Stop(); <-done })
	conn, err := grpc.NewClient("passthrough:///bufconn",
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
			return lis.DialContext(ctx)
		}),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithUnaryInterceptor(grpctransport.UnaryTraceClientInterceptor()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	h, err := NewHandler(t.Context(), conn, rec)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(h)
	t.Cleanup(ts.Close)
	o.url = ts.URL
	return o
}

func (o *observed) do(t *testing.T, method, path string, header http.Header) int {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, o.url+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range header {
		req.Header[k] = v
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if _, err := io.Copy(io.Discard, resp.Body); err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode
}

func (o *observed) spanNamed(t *testing.T, name string) tracetest.SpanStub {
	t.Helper()
	var names []string
	for _, s := range o.spans.GetSpans() {
		if s.Name == name {
			return s
		}
		names = append(names, s.Name)
	}
	t.Fatalf("no span named %q among %q", name, names)
	return tracetest.SpanStub{}
}

// A JSON call is one trace: the gateway's span, named by its route, is the
// parent of the gRPC call's span.
func TestGatewayCallIsOneTrace(t *testing.T) {
	o := startObservedGateway(t, &fakeAdmin{authorization: make(chan []string, 1)})
	if code := o.do(t, http.MethodGet, "/v1/health", nil); code != http.StatusOK {
		t.Fatalf("GET /v1/health = %d", code)
	}
	gw := o.spanNamed(t, "GET /v1/health")
	call := o.spanNamed(t, "/dispatchyard.admin.v1.AdminService/Health")
	if call.SpanContext.TraceID() != gw.SpanContext.TraceID() {
		t.Errorf("gRPC span trace %v, gateway span trace %v: want one trace",
			call.SpanContext.TraceID(), gw.SpanContext.TraceID())
	}
	if call.Parent.SpanID() != gw.SpanContext.SpanID() {
		t.Errorf("gRPC span parent %v, want the gateway span %v", call.Parent.SpanID(), gw.SpanContext.SpanID())
	}
	if !strings.Contains(o.log.String(), `"method":"GET /v1/health","code":"200"`) {
		t.Errorf("no log line for the JSON call: %s", o.log)
	}
}

// A path no route matches is recorded without its raw path, so neither a
// secret in it nor an unbounded number of paths reaches spans, logs or
// metric labels. An unknown HTTP method is recorded as OTHER.
func TestGatewayNeverRecordsRawPaths(t *testing.T) {
	o := startObservedGateway(t, &fakeAdmin{authorization: make(chan []string, 1)})
	if code := o.do(t, http.MethodGet, "/v1/"+fakeKey+"?token="+fakeKey, nil); code != http.StatusNotFound {
		t.Fatalf("unknown path = %d, want 404", code)
	}
	o.do(t, "BREW", "/v1/health", nil)
	span := o.spanNamed(t, "GET unmatched")
	o.spanNamed(t, "OTHER unmatched")
	for _, a := range span.Attributes {
		if strings.Contains(a.Value.AsString(), "FAKE") {
			t.Errorf("span attribute %s holds the path: %v", a.Key, a.Value.AsString())
		}
	}
	if strings.Contains(o.log.String(), "FAKE") || strings.Contains(o.log.String(), "BREW") {
		t.Errorf("the log holds the raw request: %s", o.log)
	}
	if !strings.Contains(o.log.String(), `"code":"404"`) {
		t.Errorf("no log line for the unknown path: %s", o.log)
	}
}

// A caller's W3C trace context in the request headers is joined.
func TestGatewayJoinsCallersTrace(t *testing.T) {
	o := startObservedGateway(t, &fakeAdmin{authorization: make(chan []string, 1)})
	const traceID = "4bf92f3577b34da6a3ce929d0e0e4736"
	o.do(t, http.MethodGet, "/v1/version", http.Header{
		"Traceparent": {"00-" + traceID + "-00f067aa0ba902b7-01"},
	})
	if got := o.spanNamed(t, "GET /v1/version").SpanContext.TraceID().String(); got != traceID {
		t.Errorf("gateway span trace %s, want the caller's %s", got, traceID)
	}
}

// Requests to a mux are counted by the pattern they matched, never by their
// path, which can hold anything.
func TestObservedNamesRequestsByTheirPattern(t *testing.T) {
	reg := observe.NewRegistry()
	rec, err := observe.NewRequests(observe.Options{Registerer: reg})
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/board/", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTeapot) })
	mux.HandleFunc("GET /only", func(http.ResponseWriter, *http.Request) {})
	h := Observed(rec, mux)
	for _, r := range [][2]string{{"GET", "/board/" + fakeKey}, {"BREW", "/board/x"}, {"GET", "/only"}, {"GET", "/nowhere/" + fakeKey}} {
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(t.Context(), r[0], r[1], http.NoBody))
	}
	w := httptest.NewRecorder()
	observe.MetricsHandler(reg).ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/metrics", http.NoBody))
	page := w.Body.String()
	for _, want := range []string{
		`dispatchyard_requests_total{code="418",method="GET /board/",transport="http"} 1`,
		`dispatchyard_requests_total{code="418",method="OTHER /board/",transport="http"} 1`,
		`dispatchyard_requests_total{code="200",method="GET GET /only",transport="http"} 1`,
		`dispatchyard_requests_total{code="404",method="GET unmatched",transport="http"} 1`,
	} {
		if !strings.Contains(page, want+"\n") {
			t.Errorf("the page lacks %s", want)
		}
	}
	if strings.Contains(page, fakeKey) {
		t.Error("the page holds a path")
	}
	Observed(nil, mux).ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/only", http.NoBody))
}
