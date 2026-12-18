//go:build integration

package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"runtime"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"

	adminv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/admin/v1"
	grpctransport "github.com/marcelomatao/dispatchyard/internal/transport/grpc"
)

type refuseAll struct{}

func (refuseAll) Authenticate(context.Context, string) (context.Context, error) {
	return nil, errors.New("no sign-in")
}

// running is a server started by startServer.
type running struct {
	addrs  Addrs
	admin  adminv1.AdminServiceClient
	stop   context.CancelFunc
	result chan error
}

// startServer runs a server on ephemeral loopback ports until the test ends.
func startServer(t *testing.T, auth grpctransport.Authenticator) *running {
	t.Helper()
	return startServerWith(t, auth, AgentSessions{})
}

// startServerWith is startServer with sessions, such as an event log.
func startServerWith(t *testing.T, auth grpctransport.Authenticator, sessions AgentSessions) *running {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	ready := make(chan Addrs, 1)
	r := &running{stop: cancel, result: make(chan error, 1)}
	go func() {
		r.result <- Run(ctx, Config{
			GRPCAddr:      "127.0.0.1:0",
			HTTPAddr:      "127.0.0.1:0",
			Version:       "v9.8.7",
			Authenticator: auth,
			Sessions:      sessions,
			Ready:         func(a Addrs) { ready <- a },
		})
	}()
	select {
	case r.addrs = <-ready:
	case err := <-r.result:
		t.Fatalf("Run returned before ready: %v", err)
	}
	t.Cleanup(func() {
		cancel()
		if err := <-r.result; err != nil {
			t.Errorf("Run: %v", err)
		}
	})
	conn, err := grpc.NewClient(r.addrs.GRPC, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	r.admin = adminv1.NewAdminServiceClient(conn)
	return r
}

func getJSON(t *testing.T, url string) (int, map[string]any) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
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
		t.Fatalf("GET %s: %q is not JSON: %v", url, raw, err)
	}
	return resp.StatusCode, body
}

func TestIntegrationHealthAndVersionOverGRPC(t *testing.T) {
	r := startServer(t, aViewer)
	health, err := r.admin.Health(t.Context(), &adminv1.HealthRequest{})
	if err != nil || health.GetStatus() != adminv1.HealthResponse_STATUS_SERVING {
		t.Errorf("Health = (%v, %v), want SERVING", health, err)
	}
	version, err := r.admin.Version(t.Context(), &adminv1.VersionRequest{})
	if err != nil || version.GetVersion() != "v9.8.7" || version.GetGoVersion() != runtime.Version() {
		t.Errorf("Version = (%v, %v), want v9.8.7 and %s", version, err, runtime.Version())
	}
}

func TestIntegrationHealthAndVersionOverJSON(t *testing.T) {
	r := startServer(t, aViewer)
	base := "http://" + r.addrs.HTTP
	code, body := getJSON(t, base+"/v1/health")
	if code != http.StatusOK || body["status"] != "STATUS_SERVING" {
		t.Errorf("GET /v1/health = %d %v, want 200 STATUS_SERVING", code, body)
	}
	code, body = getJSON(t, base+"/v1/version")
	if code != http.StatusOK || body["version"] != "v9.8.7" || body["goVersion"] != runtime.Version() {
		t.Errorf("GET /v1/version = %d %v, want 200 v9.8.7", code, body)
	}
}

// Without sign-in only Health, the liveness probe, answers.
func TestIntegrationRefusedWithoutSignIn(t *testing.T) {
	r := startServer(t, refuseAll{})
	if _, err := r.admin.Health(t.Context(), &adminv1.HealthRequest{}); err != nil {
		t.Errorf("gRPC Health = %v, want it answered", err)
	}
	_, err := r.admin.Version(t.Context(), &adminv1.VersionRequest{})
	if status.Code(err) != codes.Unauthenticated {
		t.Errorf("gRPC Version = %v, want Unauthenticated", err)
	}
	if code, body := getJSON(t, "http://"+r.addrs.HTTP+"/v1/health"); code != http.StatusOK {
		t.Errorf("GET /v1/health = %d %v, want 200", code, body)
	}
	if code, body := getJSON(t, "http://"+r.addrs.HTTP+"/v1/version"); code != http.StatusUnauthorized {
		t.Errorf("GET /v1/version = %d %v, want 401", code, body)
	}
}

// Cancelling the context stops both listeners and Run returns nil.
func TestIntegrationStopsOnCancel(t *testing.T) {
	r := startServer(t, aViewer)
	r.stop()
	select {
	case err := <-r.result:
		r.result <- nil // the cleanup waits for a result too
		if err != nil {
			t.Fatalf("Run = %v, want nil", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("Run did not return after cancel")
	}
	var d net.Dialer
	for _, addr := range []string{r.addrs.GRPC, r.addrs.HTTP} {
		if conn, err := d.DialContext(t.Context(), "tcp", addr); err == nil {
			_ = conn.Close()
			t.Errorf("%s still accepts connections after stop", addr)
		}
	}
}
