//go:build integration

package server

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/peer"

	adminv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/admin/v1"
	"github.com/marcelomatao/dispatchyard/internal/identity/local"
)

// peerRecorder lets every call through and keeps the local peer of the last.
type peerRecorder struct {
	peers chan local.Peer
}

func (r peerRecorder) Authenticate(ctx context.Context, _ string) (context.Context, error) {
	if p, ok := peer.FromContext(ctx); ok {
		if lp, ok := local.PeerOf(p.Addr); ok {
			r.peers <- lp
		}
	}
	return ctx, nil
}

// The admin API is served on the user-only socket too, each call carries
// the caller's operating system user, and the socket goes at stop.
func TestIntegrationHealthOverSocket(t *testing.T) {
	dir, err := os.MkdirTemp("", "dy")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "run", "dy.sock")

	auth := peerRecorder{peers: make(chan local.Peer, 1)}
	ctx, cancel := context.WithCancel(t.Context())
	ready := make(chan Addrs, 1)
	result := make(chan error, 1)
	go func() {
		result <- Run(ctx, Config{
			GRPCAddr: "127.0.0.1:0", HTTPAddr: "127.0.0.1:0", SocketPath: sock,
			Authenticator: auth,
			Ready:         func(a Addrs) { ready <- a },
		})
	}()
	var addrs Addrs
	select {
	case addrs = <-ready:
	case err := <-result:
		t.Fatalf("Run returned before ready: %v", err)
	}
	if addrs.Socket != sock {
		t.Errorf("Addrs.Socket = %q, want %q", addrs.Socket, sock)
	}

	conn, err := grpc.NewClient("unix:"+sock, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	health, err := adminv1.NewAdminServiceClient(conn).Health(t.Context(), &adminv1.HealthRequest{})
	if err != nil || health.GetStatus() != adminv1.HealthResponse_STATUS_SERVING {
		t.Errorf("Health over the socket = (%v, %v), want SERVING", health, err)
	}
	_ = conn.Close()
	select {
	case p := <-auth.peers:
		if int(p.UID) != os.Geteuid() || p.PID != os.Getpid() {
			t.Errorf("the call's peer = %+v, want uid %d pid %d", p, os.Geteuid(), os.Getpid())
		}
	default:
		t.Error("the call over the socket carried no local peer")
	}

	cancel()
	if err := <-result; err != nil {
		t.Fatalf("Run: %v", err)
	}
	if _, err := os.Lstat(sock); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the socket is still there after stop: %v", err)
	}
}
