package plugin

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"

	notifierv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/plugin/notifier/v1"
	pluginv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/plugin/v1"
	"github.com/marcelomatao/dispatchyard/sdk/go/plugin/contract"
)

const testManifest = `{"name": "test", "kind": "notifier", "version": "0.1.0", "needs": [
	{"name": "channel", "kind": "setting", "why": "where"},
	{"name": "colour", "kind": "setting", "why": "blue when left out", "optional": true}]}`

// told is a notifier that keeps what it was told, and panics when asked to.
type told struct {
	notifierv1.UnimplementedNotifierServer
	grants Grants
}

func (n *told) Notify(_ context.Context, r *notifierv1.NotifyRequest) (*notifierv1.NotifyResponse, error) {
	if r.GetQuestion() == "panic" {
		panic("as asked")
	}
	return &notifierv1.NotifyResponse{}, nil
}

// start serves p on a socket until the test ends, and connects to it.
func start(t *testing.T, p Plugin) *grpc.ClientConn {
	t.Helper()
	dir, err := os.MkdirTemp("", "dyk") // short, as a socket's path is
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	path := filepath.Join(dir, "p.sock")
	ctx, stop := context.WithCancel(context.WithoutCancel(t.Context()))
	done := make(chan error, 1)
	go func() { done <- Serve(ctx, path, p) }()
	t.Cleanup(func() {
		stop()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("Serve: %v", err)
			}
		case <-time.After(10 * time.Second):
			t.Error("Serve did not end")
		}
	})
	conn, err := grpc.NewClient("unix:"+path, grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithDefaultCallOptions(grpc.WaitForReady(true)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

func TestServe(t *testing.T) {
	n := &told{}
	conn := start(t, Plugin{Manifest: []byte(testManifest), Register: func(s grpc.ServiceRegistrar) { notifierv1.RegisterNotifierServer(s, n) },
		Configure: func(_ context.Context, g Grants) error {
			if !strings.HasPrefix(g["channel"], "#") {
				return errors.New("channel is not a channel")
			}
			n.grants = g
			return nil
		}})
	contract.Plugin(t, conn, []byte(testManifest))

	base, kind := pluginv1.NewPluginClient(conn), notifierv1.NewNotifierClient(conn)
	notify := func(q string) codes.Code {
		_, err := kind.Notify(t.Context(), &notifierv1.NotifyRequest{Question: q})
		return status.Code(err)
	}
	configure := func(pairs ...string) error {
		r := &pluginv1.ConfigureRequest{}
		for i := 0; i < len(pairs); i += 2 {
			r.Grants = append(r.Grants, &pluginv1.Grant{Need: pairs[i], Value: pairs[i+1]})
		}
		_, err := base.Configure(t.Context(), r)
		return err
	}
	if got := notify("x"); got != codes.FailedPrecondition {
		t.Errorf("before it is configured: %v", got)
	}
	for name, err := range map[string]error{"a need not granted": configure("colour", "red"), "a wrong grant": configure("channel", "blockers")} {
		if status.Code(err) != codes.InvalidArgument || !strings.Contains(err.Error(), "channel") {
			t.Errorf("%s: %v", name, err)
		}
	}
	if got := notify("x"); got != codes.FailedPrecondition {
		t.Errorf("after grants it refused: %v", got)
	}
	if err := configure("channel", "#ops"); err != nil {
		t.Fatal(err)
	}
	if _, ok := n.grants["colour"]; ok || n.grants["channel"] != "#ops" {
		t.Errorf("granted %v", n.grants)
	}
	if got := notify("x"); got != codes.OK {
		t.Errorf("configured: %v", got)
	}
	if got := notify("panic"); got != codes.Internal {
		t.Errorf("a call that panics: %v", got)
	}
	if got := notify("x"); got != codes.OK {
		t.Errorf("after a panic: %v", got)
	}
}

func TestServeRefuses(t *testing.T) {
	good := Plugin{Manifest: []byte(testManifest), Configure: func(context.Context, Grants) error { return nil }, Register: func(grpc.ServiceRegistrar) {}}
	for name, change := range map[string]func(*Plugin){
		"no manifest":  func(p *Plugin) { p.Manifest = nil },
		"no Configure": func(p *Plugin) { p.Configure = nil },
		"no Register":  func(p *Plugin) { p.Register = nil },
	} {
		p := good
		change(&p)
		if err := Serve(t.Context(), filepath.Join(t.TempDir(), "s"), p); err == nil {
			t.Errorf("%s: served", name)
		}
	}
	t.Setenv(EnvSocket, "")
	if code := run(good); code != 2 {
		t.Errorf("with no socket: exit %d, want 2", code)
	}
}
