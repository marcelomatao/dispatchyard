package modelaccount

import (
	"context"
	"net"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"

	modelaccountv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/plugin/modelaccount/v1"
	pluginv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/plugin/v1"
	"github.com/marcelomatao/dispatchyard/internal/plugins"
)

// Serve serves p on the unix socket at path until ctx ends, then stops and
// ends the accounts' keys. A call under way is not waited for: it can take
// longer than the broker gives a plugin to stop.
func Serve(ctx context.Context, path string, p *Accounts) error {
	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "unix", path)
	if err != nil {
		return err
	}
	s := grpc.NewServer(plugins.ServerOptions()...)
	healthpb.RegisterHealthServer(s, health.NewServer())
	pluginv1.RegisterPluginServer(s, p)
	modelaccountv1.RegisterModelAccountServer(s, p)
	stop := context.AfterFunc(ctx, s.Stop)
	defer stop()
	err = s.Serve(ln)
	end, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	p.Close(end)
	return err
}
