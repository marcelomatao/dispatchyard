package grpctransport

import (
	"context"
	"net"
	"runtime"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/test/bufconn"

	adminv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/admin/v1"
	"github.com/marcelomatao/dispatchyard/internal/identity/role"
)

// startBufconn serves srv on an in-memory listener and returns a client.
func startBufconn(t *testing.T, srv *Server) adminv1.AdminServiceClient {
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
		grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return adminv1.NewAdminServiceClient(conn)
}

func TestServerHealthAndVersion(t *testing.T) {
	srv, err := New(Options{Version: "v1.2.3", Authenticator: as(role.NewIdentity("viewer", 0, role.Viewer))})
	if err != nil {
		t.Fatal(err)
	}
	client := startBufconn(t, srv)

	health, err := client.Health(t.Context(), &adminv1.HealthRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if health.GetStatus() != adminv1.HealthResponse_STATUS_SERVING {
		t.Errorf("health %v, want SERVING", health.GetStatus())
	}
	version, err := client.Version(t.Context(), &adminv1.VersionRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if version.GetVersion() != "v1.2.3" || version.GetGoVersion() != runtime.Version() {
		t.Errorf("version (%q, %q), want (v1.2.3, %q)",
			version.GetVersion(), version.GetGoVersion(), runtime.Version())
	}
}

// Once shutdown starts, health says the broker takes no new work.
func TestHealthNotServingWhenStopping(t *testing.T) {
	admin := &adminService{}
	resp, err := admin.Health(t.Context(), &adminv1.HealthRequest{})
	if err != nil || resp.GetStatus() != adminv1.HealthResponse_STATUS_SERVING {
		t.Fatalf("before stop: (%v, %v), want SERVING", resp, err)
	}
	admin.stopping.Store(true)
	resp, err = admin.Health(t.Context(), &adminv1.HealthRequest{})
	if err != nil || resp.GetStatus() != adminv1.HealthResponse_STATUS_NOT_SERVING {
		t.Fatalf("after stop: (%v, %v), want NOT_SERVING", resp, err)
	}
}

func TestNewNeedsAuthenticator(t *testing.T) {
	if _, err := New(Options{Version: "dev"}); err == nil {
		t.Error("New with no authenticator succeeded, want an error")
	}
}

// A Serve that starts after Shutdown returns nil and closes its listener, so
// a server stopped before its serving goroutine ran still stops cleanly.
func TestServeAfterShutdown(t *testing.T) {
	srv, err := New(Options{Version: "dev", Authenticator: as(role.NewIdentity("viewer", 0, role.Viewer))})
	if err != nil {
		t.Fatal(err)
	}
	srv.Shutdown(t.Context())
	lis := bufconn.Listen(1 << 10)
	if err := srv.Serve(lis); err != nil {
		t.Errorf("Serve after Shutdown = %v, want nil", err)
	}
	if _, err := lis.DialContext(t.Context()); err == nil {
		t.Error("the listener still accepts connections")
	}
}

// TestEveryMethodHasAPermission fails when a method the server registers has
// no entry in the permissions table, or the table names a method the server
// does not have, so a new method cannot be added without deciding who may
// call it.
func TestEveryMethodHasAPermission(t *testing.T) {
	srv, err := New(Options{Version: "dev", Authenticator: &fakeAuth{}})
	if err != nil {
		t.Fatal(err)
	}
	perms := adminPermissions()
	registered := make(map[string]bool)
	for svc, info := range srv.grpc.GetServiceInfo() {
		for _, m := range info.Methods {
			name := "/" + svc + "/" + m.Name
			registered[name] = true
			if _, ok := perms[name]; !ok {
				t.Errorf("method %s has no permission: add it to adminPermissions", name)
			}
		}
	}
	if len(registered) == 0 {
		t.Fatal("the server registers no methods")
	}
	for name := range perms {
		if !registered[name] {
			t.Errorf("adminPermissions names %s, which the server does not register", name)
		}
	}
}

// TestHealthIsPublic: the liveness probe needs no sign-in, and is the only
// method that does not.
func TestHealthIsPublic(t *testing.T) {
	for name, p := range adminPermissions() {
		if public := name == adminv1.AdminService_Health_FullMethodName; (p == role.Public) != public {
			t.Errorf("%s is %s", name, p)
		}
	}
}
