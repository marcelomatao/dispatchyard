package slack

import (
	"context"
	"net"

	"google.golang.org/grpc"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"

	notifierv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/plugin/notifier/v1"
	pluginv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/plugin/v1"
	"github.com/marcelomatao/dispatchyard/internal/plugins"
)

// Serve serves n on the unix socket at path until ctx ends, then stops
// once the calls under way are done.
func Serve(ctx context.Context, path string, n *Notifier) error {
	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "unix", path)
	if err != nil {
		return err
	}
	s := grpc.NewServer(plugins.ServerOptions()...)
	healthpb.RegisterHealthServer(s, health.NewServer())
	pluginv1.RegisterPluginServer(s, n)
	notifierv1.RegisterNotifierServer(s, n)
	stop := context.AfterFunc(ctx, s.GracefulStop)
	defer stop()
	return s.Serve(ln)
}
