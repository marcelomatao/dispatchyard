package grpctransport

import (
	"context"
	"crypto/x509"
	"net/http/httptest"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"

	adminv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/admin/v1"
	"github.com/marcelomatao/dispatchyard/internal/identity/role"
)

// The server answers gRPC calls an HTTP/2 server hands it, so it can share
// a TLS listener with web pages.
func TestServerServesHTTP(t *testing.T) {
	srv, err := New(Options{Version: "v1.2.3", Authenticator: as(role.NewIdentity("viewer", 0, role.Viewer))})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewUnstartedServer(srv)
	ts.EnableHTTP2 = true
	ts.StartTLS()
	t.Cleanup(ts.Close)
	roots := x509.NewCertPool()
	roots.AddCert(ts.Certificate())
	conn, err := grpc.NewClient(ts.Listener.Addr().String(),
		grpc.WithTransportCredentials(credentials.NewClientTLSFromCert(roots, "example.com")))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	got, err := adminv1.NewAdminServiceClient(conn).Version(t.Context(), &adminv1.VersionRequest{})
	if err != nil || got.GetVersion() != "v1.2.3" {
		t.Errorf("Version = %v, %v", got, err)
	}
}

// Pipe gives a gateway in the same process a connection with no socket,
// whose calls pass the same sign-in check.
func TestServerPipe(t *testing.T) {
	srv, err := New(Options{Version: "v1.2.3", Authenticator: as(role.NewIdentity("viewer", 0, role.Viewer))})
	if err != nil {
		t.Fatal(err)
	}
	conn, done, err := srv.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	got, err := adminv1.NewAdminServiceClient(conn).Version(t.Context(), &adminv1.VersionRequest{})
	if err != nil || got.GetVersion() != "v1.2.3" {
		t.Errorf("Version = %v, %v", got, err)
	}
	if err := conn.Close(); err != nil {
		t.Error(err)
	}
	srv.Shutdown(context.Background())
	if err := <-done; err != nil {
		t.Errorf("serving the pipe: %v", err)
	}
}
