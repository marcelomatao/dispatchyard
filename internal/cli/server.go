package cli

import (
	"context"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"

	"github.com/marcelomatao/dispatchyard/internal/config"
	"github.com/marcelomatao/dispatchyard/internal/identity/agent"
	"github.com/marcelomatao/dispatchyard/internal/identity/oidc"
	"github.com/marcelomatao/dispatchyard/internal/observe"
	"github.com/marcelomatao/dispatchyard/internal/server"
	"github.com/marcelomatao/dispatchyard/internal/store/sqlite"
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
			"user's own processes only, who call as the install's operator; the "+
			"loopback ports answer only Health. Its directory is made with mode 0700 "+
			"when missing, and refused when other users can reach it (empty serves none)")
	mcpSocket := fs.String("mcp-socket", "",
		"`path` of a Unix socket to serve the MCP tools on to agents, over streamable "+
			"HTTP at /mcp, to this user's own processes only, with the same checks as "+
			"--socket; agents started as a command reach it through `dispatchyard mcp` "+
			"(empty serves none)")
	dataDir := fs.String("data-dir", "",
		"`folder` of the local-mode event log, events.db, where agents' sessions are "+
			"recorded; made with mode 0700 when missing (empty: register and heartbeat are "+
			"not available). Settings with data_dir set it too")
	configPath := fs.String("config", "",
		"`path` of a JSON settings file; with it, or with DISPATCHYARD_MODE set, the "+
			"settings (and their DISPATCHYARD_ variables) decide the mode. Cluster mode "+
			"serves on its listen address, over TLS, with sign-in for people")
	return func(ctx context.Context, version string, _, stderr io.Writer) int {
		if *configPath != "" || os.Getenv("DISPATCHYARD_MODE") != "" {
			s, err := config.Load(*configPath, os.Environ())
			if err != nil {
				printf(stderr, "dispatchyard server: %v\n", err)
				return 2
			}
			if s.Mode == config.ModeCluster {
				return runCluster(ctx, fs, s, version, stderr)
			}
			if *dataDir == "" {
				*dataDir = s.DataDir
			}
		}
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
		owner, ok := localOwner()
		if !ok {
			printf(stderr, "dispatchyard server: this system gives no user id for the local owner\n")
			return 1
		}
		if *socket == "" {
			log.WarnContext(ctx, "no --socket: only Health can be called, since the loopback "+
				"ports cannot tell who calls; the owner's calls go through the socket")
		}
		store, err := openLocalLog(ctx, *dataDir)
		if err != nil {
			log.ErrorContext(ctx, "open the event log", "err", err)
			return 1
		}
		var sessions server.AgentSessions
		if store == nil {
			log.WarnContext(ctx, "no --data-dir: the broker keeps no event log, so the MCP tools "+
				"register and heartbeat are not available")
		} else {
			defer func() {
				if err := store.Close(); err != nil {
					log.ErrorContext(ctx, "close the event log", "err", err)
				}
			}()
			sessions.Store = store
		}
		err = server.Run(ctx, server.Config{
			GRPCAddr:      *grpcAddr,
			HTTPAddr:      *httpAddr,
			MetricsAddr:   *metricsAddr,
			SocketPath:    *socket,
			MCPSocketPath: *mcpSocket,
			Version:       version,
			Sessions:      sessions,
			Authenticator: owner,
			Logger:        log,
		})
		if err != nil {
			log.ErrorContext(ctx, "server failed", "err", err)
			return 1
		}
		return 0
	}
}

// localOwner returns the authenticator of local mode: a call through the
// socket from this process's own user runs as the operator of the
// single-user install (role.LocalOwner); any other call has no identity.
func localOwner() (grpctransport.LocalOwner, bool) {
	uid := os.Geteuid()
	if uid < 0 || uint64(uid) > math.MaxUint32 {
		return grpctransport.LocalOwner{}, false
	}
	return grpctransport.LocalOwner{UID: uint32(uid)}, true
}

// openLocalLog opens the local-mode event log in dir, making dir with mode
// 0700 when it is missing. It returns nil for an empty dir.
func openLocalLog(ctx context.Context, dir string) (*sqlite.Store, error) {
	if dir == "" {
		return nil, nil
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("event log: %w", err)
	}
	store, err := sqlite.Open(ctx, filepath.Join(dir, "events.db"))
	if err != nil {
		return nil, fmt.Errorf("event log: %w", err)
	}
	return store, nil
}

// localFlags are the server flags of local mode only.
var localFlags = []string{"grpc-addr", "http-addr", "metrics-addr", "socket", "mcp-socket", "data-dir"}

// runCluster runs a cluster-mode server with settings s, which Load checked.
func runCluster(ctx context.Context, fs *flag.FlagSet, s config.Settings, version string, stderr io.Writer) int {
	var set []string
	fs.Visit(func(f *flag.Flag) {
		for _, name := range localFlags {
			if f.Name == name {
				set = append(set, "--"+name)
			}
		}
	})
	if len(set) > 0 {
		printf(stderr, "dispatchyard server: %s: these flags are for local mode; "+
			"cluster mode serves on the listen setting only\n", strings.Join(set, ", "))
		return 2
	}
	roles, err := config.LoadRoles(s.RolesFile)
	if err != nil {
		printf(stderr, "dispatchyard server: %v\n", err)
		return 2
	}
	agents, err := config.LoadAgents(s.AgentsFile, s.AuthServers())
	if err != nil {
		printf(stderr, "dispatchyard server: %v\n", err)
		return 2
	}
	log := observe.NewLogger(stderr, nil)
	err = server.RunCluster(ctx, server.ClusterConfig{
		Listen:      s.Listen,
		TLSCertFile: s.TLSCertFile,
		TLSKeyFile:  s.TLSKeyFile,
		SignIn: oidc.Config{
			Issuer:       s.OIDCIssuer,
			ClientID:     s.OIDCClientID,
			ClientSecret: s.OIDCClientSecret.Reveal(),
			PublicURL:    s.PublicURL,
		},
		Roles: roles,
		Agents: agent.Config{
			Resource:             s.MCPResource,
			AuthorizationServers: s.AuthServers(),
			Agents:               agents,
		},
		Version: version,
		Logger:  log,
	})
	if err != nil {
		log.ErrorContext(ctx, "server failed", "err", err)
		return 1
	}
	return 0
}
