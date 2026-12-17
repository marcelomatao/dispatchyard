package cli

import (
	"context"
	"flag"
	"io"

	"github.com/marcelomatao/dispatchyard/internal/observe"
	"github.com/marcelomatao/dispatchyard/internal/server"
	grpctransport "github.com/marcelomatao/dispatchyard/internal/transport/grpc"
)

// serverFlags adds the server command's flags to fs.
func serverFlags(fs *flag.FlagSet) runFunc {
	grpcAddr := fs.String("grpc-addr", "127.0.0.1:7070",
		"loopback `host:port` for the gRPC admin API (port 0 picks a free port)")
	httpAddr := fs.String("http-addr", "127.0.0.1:7080",
		"loopback `host:port` for the admin API's JSON gateway (port 0 picks a free port)")
	metricsAddr := fs.String("metrics-addr", "127.0.0.1:7090",
		"loopback `host:port` for the Prometheus metrics page, /metrics "+
			"(port 0 picks a free port; empty serves none)")
	socket := fs.String("socket", "",
		"`path` of a Unix socket to serve the gRPC admin API on as well, to this "+
			"user's own processes only; its directory is made with mode 0700 when "+
			"missing, and refused when other users can reach it (empty serves none)")
	return func(ctx context.Context, version string, _, stderr io.Writer) int {
		addrs := []string{*grpcAddr, *httpAddr}
		if *metricsAddr != "" {
			addrs = append(addrs, *metricsAddr)
		}
		for _, addr := range addrs {
			if err := server.CheckLoopback(addr); err != nil {
				printf(stderr, "dispatchyard server: %v: until sign-in is built, "+
					"the server listens on loopback only\n", err)
				return 2
			}
		}
		// Every line, request lines included, goes through the masking.
		log := observe.NewLogger(stderr, nil)
		log.WarnContext(ctx, "sign-in is not built yet: every admin API call is allowed, "+
			"so the server listens on loopback only")
		err := server.Run(ctx, server.Config{
			GRPCAddr:      *grpcAddr,
			HTTPAddr:      *httpAddr,
			MetricsAddr:   *metricsAddr,
			SocketPath:    *socket,
			Version:       version,
			Authenticator: grpctransport.AllowAllUntilSignIn{},
			Logger:        log,
		})
		if err != nil {
			log.ErrorContext(ctx, "server failed", "err", err)
			return 1
		}
		return 0
	}
}
