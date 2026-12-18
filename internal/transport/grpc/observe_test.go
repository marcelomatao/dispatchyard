package grpctransport

import (
	"bytes"
	"context"
	"errors"
	"net"
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"

	adminv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/admin/v1"
	"github.com/marcelomatao/dispatchyard/internal/identity/role"
	"github.com/marcelomatao/dispatchyard/internal/observe"
)

const healthMethod = "/dispatchyard.admin.v1.AdminService/Health"

// recorder is an observe.Requests whose spans and log the test can read.
type recorder struct {
	requests *observe.Requests
	spans    *tracetest.InMemoryExporter
	tp       *sdktrace.TracerProvider
	log      *bytes.Buffer
}

func newRecorder(t *testing.T) *recorder {
	t.Helper()
	r := &recorder{spans: tracetest.NewInMemoryExporter(), log: &bytes.Buffer{}}
	r.tp = sdktrace.NewTracerProvider(sdktrace.WithSyncer(r.spans))
	t.Cleanup(func() { _ = r.tp.Shutdown(context.Background()) })
	var err error
	r.requests, err = observe.NewRequests(observe.Options{
		Logger:         observe.NewLogger(r.log, nil),
		TracerProvider: r.tp,
		Registerer:     prometheus.NewRegistry(),
	})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// spanNamed returns the one span named name.
func (r *recorder) spanNamed(t *testing.T, name string) tracetest.SpanStub {
	t.Helper()
	var found []tracetest.SpanStub
	for _, s := range r.spans.GetSpans() {
		if s.Name == name {
			found = append(found, s)
		}
	}
	if len(found) != 1 {
		t.Fatalf("%d spans named %s, want 1: %v", len(found), name, r.spans.GetSpans())
	}
	return found[0]
}

// dialBufconn serves srv on an in-memory listener and returns a client whose
// connection carries trace context, as the JSON gateway's does.
func dialBufconn(t *testing.T, srv *Server) adminv1.AdminServiceClient {
	t.Helper()
	lis := bufconn.Listen(1 << 20)
	done := make(chan error, 1)
	go func() { done <- srv.Serve(lis) }()
	t.Cleanup(func() {
		srv.Shutdown(context.Background())
		if err := <-done; err != nil {
			t.Errorf("serve: %v", err)
		}
	})
	conn, err := grpc.NewClient("passthrough:///bufconn",
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
			return lis.DialContext(ctx)
		}),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithUnaryInterceptor(UnaryTraceClientInterceptor()),
		grpc.WithStreamInterceptor(StreamTraceClientInterceptor()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return adminv1.NewAdminServiceClient(conn)
}

// A call made under a span on a tracing connection is recorded as a server
// span in the same trace, a child of the caller's span.
func TestServerTracesCallsInCallersTrace(t *testing.T) {
	rec := newRecorder(t)
	srv, err := New(Options{Version: "dev", Authenticator: as(role.NewIdentity("viewer", 0, role.Viewer)), Requests: rec.requests})
	if err != nil {
		t.Fatal(err)
	}
	client := dialBufconn(t, srv)
	ctx, parent := rec.tp.Tracer("test").Start(t.Context(), "caller")
	if _, err := client.Health(ctx, &adminv1.HealthRequest{}); err != nil {
		t.Fatal(err)
	}
	parent.End()

	span := rec.spanNamed(t, healthMethod)
	if span.SpanContext.TraceID() != parent.SpanContext().TraceID() {
		t.Errorf("server span trace %v, want the caller's %v",
			span.SpanContext.TraceID(), parent.SpanContext().TraceID())
	}
	if span.Parent.SpanID() != parent.SpanContext().SpanID() || !span.Parent.IsRemote() {
		t.Errorf("server span parent %v, want the caller's remote span %v",
			span.Parent, parent.SpanContext().SpanID())
	}
	if !strings.Contains(rec.log.String(), `"code":"OK"`) {
		t.Errorf("no log line for the call: %s", rec.log)
	}
}

// A call that sign-in refuses is still recorded, because the observe
// interceptor runs outside the sign-in one.
func TestServerRecordsRefusedCalls(t *testing.T) {
	rec := newRecorder(t)
	srv, err := New(Options{
		Version: "dev", Authenticator: &fakeAuth{err: errors.New("no token")}, Requests: rec.requests,
	})
	if err != nil {
		t.Fatal(err)
	}
	// Health is public, so the refused call is Version.
	_, err = dialBufconn(t, srv).Version(t.Context(), &adminv1.VersionRequest{})
	if status.Code(err) != codes.Unauthenticated {
		t.Fatalf("Version = %v, want Unauthenticated", err)
	}
	span := rec.spanNamed(t, adminv1.AdminService_Version_FullMethodName)
	if got := attr(span, "dispatchyard.code"); got != "Unauthenticated" {
		t.Errorf("span code %q, want Unauthenticated", got)
	}
	if !strings.Contains(rec.log.String(), `"code":"Unauthenticated"`) {
		t.Errorf("no log line for the refused call: %s", rec.log)
	}
}

func attr(span tracetest.SpanStub, key string) string {
	for _, a := range span.Attributes {
		if string(a.Key) == key {
			return a.Value.AsString()
		}
	}
	return ""
}

// A streaming call is recorded too, and its handler sees the span.
func TestStreamObserveInterceptor(t *testing.T) {
	rec := newRecorder(t)
	const method = "/svc/Watch"
	var inCall trace.SpanContext
	handler := func(_ any, ss grpc.ServerStream) error {
		inCall = trace.SpanContextFromContext(ss.Context())
		return status.Error(codes.Unavailable, "gone")
	}
	err := StreamObserveInterceptor(rec.requests)(nil, fakeStream{ctx: t.Context()},
		&grpc.StreamServerInfo{FullMethod: method}, handler)
	if status.Code(err) != codes.Unavailable {
		t.Fatalf("err %v, want Unavailable", err)
	}
	span := rec.spanNamed(t, method)
	if span.SpanContext.SpanID() != inCall.SpanID() {
		t.Error("the handler did not run in the call's span")
	}
	if got := attr(span, "dispatchyard.code"); got != "Unavailable" {
		t.Errorf("span code %q, want Unavailable", got)
	}
}

// The client interceptor writes the caller's span into the call's metadata,
// replacing any traceparent already there.
func TestTraceClientInterceptorWritesTraceparent(t *testing.T) {
	rec := newRecorder(t)
	ctx, span := rec.tp.Tracer("test").Start(t.Context(), "caller")
	defer span.End()
	ctx = metadata.AppendToOutgoingContext(ctx, "traceparent", "forged")
	var sent metadata.MD
	invoker := func(ctx context.Context, _ string, _, _ any, _ *grpc.ClientConn, _ ...grpc.CallOption) error {
		sent, _ = metadata.FromOutgoingContext(ctx)
		return nil
	}
	if err := UnaryTraceClientInterceptor()(ctx, healthMethod, nil, nil, nil, invoker); err != nil {
		t.Fatal(err)
	}
	got := sent.Get("traceparent")
	if len(got) != 1 || !strings.Contains(got[0], span.SpanContext().TraceID().String()) {
		t.Errorf("traceparent %v, want one value naming trace %v", got, span.SpanContext().TraceID())
	}
}
