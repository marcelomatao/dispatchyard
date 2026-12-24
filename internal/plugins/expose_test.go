package plugins

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/status"

	runnerv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/plugin/runner/v1"
	pluginv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/plugin/v1"
)

// remote is a plugin that serves in this process. Its Run writes each
// argument back, or waits for the call to be cancelled and says so.
type remote struct {
	pluginv1.UnimplementedPluginServer
	runnerv1.UnimplementedRunnerServer
	configured, cancelled chan struct{}
}

func (*remote) Describe(context.Context, *pluginv1.DescribeRequest) (*pluginv1.DescribeResponse, error) {
	return &pluginv1.DescribeResponse{Name: "remote", Kind: "runner", Version: "1.0.0"}, nil
}

func (r *remote) Configure(context.Context, *pluginv1.ConfigureRequest) (*pluginv1.ConfigureResponse, error) {
	close(r.configured)
	return &pluginv1.ConfigureResponse{}, nil
}

func (r *remote) Run(q *runnerv1.RunRequest, s runnerv1.Runner_RunServer) error {
	if q.GetLeaseId() == "wait" {
		<-s.Context().Done()
		close(r.cancelled)
		return s.Context().Err()
	}
	for _, a := range q.GetArgv() {
		if err := s.Send(&runnerv1.RunEvent{Event: &runnerv1.RunEvent_Output{Output: &runnerv1.Output{Data: []byte(a)}}}); err != nil {
			return err
		}
	}
	return status.Error(codes.NotFound, "no such machine")
}

// serveOn serves s on a unix socket in a short folder, until t ends.
func serveOn(t *testing.T, s *grpc.Server) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "dyx")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	path := filepath.Join(dir, "s")
	var lc net.ListenConfig
	lis, err := lc.Listen(t.Context(), "unix", path)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { defer close(done); _ = s.Serve(lis) }()
	t.Cleanup(func() { s.Stop(); <-done })
	return path
}

// startRemote serves a plugin, relayed as Expose relays one, and returns it
// with the socket the broker would name.
func startRemote(t *testing.T) (*remote, string) {
	t.Helper()
	r := &remote{configured: make(chan struct{}), cancelled: make(chan struct{})}
	s := grpc.NewServer()
	healthpb.RegisterHealthServer(s, health.NewServer())
	pluginv1.RegisterPluginServer(s, r)
	runnerv1.RegisterRunnerServer(s, r)
	conn, err := grpc.NewClient("unix://"+serveOn(t, s), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return r, serveOn(t, grpc.NewServer(grpc.ForceServerCodecV2(frames{}), grpc.UnknownServiceHandler(relay(conn))))
}

// The broker reaches a plugin that runs elsewhere through its socket: its
// streams, its errors and a call's cancelling pass through, and its grants
// are not the broker's to give.
func TestAPluginOnASocket(t *testing.T) {
	r, sock := startRemote(t)
	h := &Host{Approvals: Approvals{Plugins: []Approval{{Name: "remote", Socket: sock}}}}
	if err := h.Check(); err != nil {
		t.Errorf("Check: %v", err)
	}
	p, err := h.Start(t.Context(), "remote")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = p.Stop() }()
	if p.Manifest.Kind != "runner" || p.Manifest.Version != "1.0.0" {
		t.Errorf("it is %+v", p.Manifest)
	}
	_, err = pluginv1.NewPluginClient(p.Conn).Configure(t.Context(), &pluginv1.ConfigureRequest{})
	if status.Code(err) != codes.PermissionDenied {
		t.Errorf("Configure: %v, want PermissionDenied", err)
	}
	select {
	case <-r.configured:
		t.Error("the plugin was configured through the socket")
	default:
	}
	runner := runnerv1.NewRunnerClient(p.Conn)
	stream, err := runner.Run(t.Context(), &runnerv1.RunRequest{Argv: []string{"one", "", strings.Repeat("x", 100<<10)}})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for {
		e, rerr := stream.Recv()
		if rerr != nil {
			err = rerr
			break
		}
		got = append(got, string(e.GetOutput().GetData()))
	}
	if len(got) != 3 || got[0] != "one" || got[1] != "" || len(got[2]) != 100<<10 {
		t.Errorf("the stream gave %d messages", len(got))
	}
	if status.Code(err) != codes.NotFound || status.Convert(err).Message() != "no such machine" {
		t.Errorf("the stream ended with %v, want the plugin's own NotFound", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	if _, err := runner.Run(ctx, &runnerv1.RunRequest{LeaseId: "wait"}); err != nil {
		t.Fatal(err)
	}
	time.AfterFunc(50*time.Millisecond, cancel)
	select {
	case <-r.cancelled:
	case <-time.After(5 * time.Second):
		t.Error("cancelling the call did not reach the plugin")
	}
}

func TestStartRefusesTheWrongPluginOnASocket(t *testing.T) {
	_, sock := startRemote(t)
	h := &Host{Approvals: Approvals{Plugins: []Approval{{Name: "vault", Socket: sock}, {Name: "gone", Socket: sock + "x"}}},
		StartTimeout: 300 * time.Millisecond}
	if _, err := h.Start(t.Context(), "vault"); !errors.Is(err, ErrNotApproved) {
		t.Errorf("another plugin there: %v, want ErrNotApproved", err)
	}
	if _, err := h.Start(t.Context(), "gone"); err == nil || !strings.Contains(err.Error(), "did not serve") {
		t.Errorf("no plugin there: %v", err)
	}
	if err := h.Expose(t.Context(), "vault", sock); !errors.Is(err, ErrInvalid) {
		t.Errorf("Expose with the broker's own plugins file: %v, want ErrInvalid", err)
	}
}
