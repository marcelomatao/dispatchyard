package httptransport

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"

	adminv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/admin/v1"
)

// fakeAdmin answers Health and Version, or refuses every call with refuse,
// and records the authorization metadata it was sent.
type fakeAdmin struct {
	adminv1.UnimplementedAdminServiceServer
	refuse        error
	authorization chan []string
}

func (f *fakeAdmin) Health(ctx context.Context, _ *adminv1.HealthRequest) (*adminv1.HealthResponse, error) {
	md, _ := metadata.FromIncomingContext(ctx)
	f.authorization <- md.Get("authorization")
	if f.refuse != nil {
		return nil, f.refuse
	}
	return &adminv1.HealthResponse{Status: adminv1.HealthResponse_STATUS_SERVING}, nil
}

func (f *fakeAdmin) Version(context.Context, *adminv1.VersionRequest) (*adminv1.VersionResponse, error) {
	if f.refuse != nil {
		return nil, f.refuse
	}
	return &adminv1.VersionResponse{Version: "v1.2.3", GoVersion: "go1.0"}, nil
}

// startGateway serves admin over an in-memory gRPC connection and returns
// the gateway in front of it.
func startGateway(t *testing.T, admin *fakeAdmin) *httptest.Server {
	t.Helper()
	lis := bufconn.Listen(1 << 20)
	srv := grpc.NewServer()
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
		grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	h, err := NewHandler(t.Context(), conn, nil)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(h)
	t.Cleanup(ts.Close)
	return ts
}

func get(t *testing.T, url string, header http.Header) (int, map[string]any) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url, nil)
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
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	var body map[string]any
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatalf("GET %s: body %q is not JSON: %v", url, raw, err)
	}
	return resp.StatusCode, body
}

func TestGatewayRoutes(t *testing.T) {
	admin := &fakeAdmin{authorization: make(chan []string, 1)}
	ts := startGateway(t, admin)

	code, body := get(t, ts.URL+"/v1/health", nil)
	if code != http.StatusOK || body["status"] != "STATUS_SERVING" {
		t.Errorf("GET /v1/health: %d %v, want 200 with status STATUS_SERVING", code, body)
	}
	<-admin.authorization

	code, body = get(t, ts.URL+"/v1/version", nil)
	if code != http.StatusOK || body["version"] != "v1.2.3" || body["goVersion"] != "go1.0" {
		t.Errorf("GET /v1/version: %d %v, want 200 with the version", code, body)
	}
}

// The Authorization header reaches the gRPC server, where sign-in will read it.
func TestGatewayForwardsAuthorization(t *testing.T) {
	admin := &fakeAdmin{authorization: make(chan []string, 1)}
	ts := startGateway(t, admin)
	get(t, ts.URL+"/v1/health", http.Header{"Authorization": {"Bearer test-token"}})
	if got := <-admin.authorization; len(got) != 1 || got[0] != "Bearer test-token" {
		t.Errorf("the server got authorization %q, want the request's header", got)
	}
}

func TestGatewayErrors(t *testing.T) {
	admin := &fakeAdmin{
		refuse:        status.Error(codes.Unauthenticated, "sign-in required"),
		authorization: make(chan []string, 1),
	}
	ts := startGateway(t, admin)

	code, body := get(t, ts.URL+"/v1/health", nil)
	if code != http.StatusUnauthorized || body["message"] != "sign-in required" {
		t.Errorf("refused call: %d %v, want 401 with the gRPC message", code, body)
	}
	if code, _ := get(t, ts.URL+"/v1/nothing", nil); code != http.StatusNotFound {
		t.Errorf("unknown route: %d, want 404", code)
	}
}

func TestNewServerSetsLimits(t *testing.T) {
	srv := NewServer(http.NotFoundHandler())
	if srv.ReadHeaderTimeout == 0 || srv.ReadTimeout == 0 || srv.WriteTimeout == 0 ||
		srv.IdleTimeout == 0 || srv.MaxHeaderBytes == 0 {
		t.Errorf("server limits not all set: %+v", srv)
	}
	big := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", io.LimitReader(zeros{}, maxBodyBytes+1))
	rec := httptest.NewRecorder()
	NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := io.ReadAll(r.Body); err == nil {
			t.Error("read a body over the limit without an error")
		}
		w.WriteHeader(http.StatusRequestEntityTooLarge)
	})).Handler.ServeHTTP(rec, big)
}

type zeros struct{}

func (zeros) Read(p []byte) (int, error) { clear(p); return len(p), nil }
