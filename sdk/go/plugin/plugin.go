// Package plugin is the kit for writing a Dispatchyard plugin in Go: it does
// what every plugin's program does, so a plugin is a manifest, a function
// that takes what an admin granted, and the service of its kind.
//
// The broker starts a plugin with an empty environment but for the path of
// a unix socket. The program serves gRPC there: the health service, the
// Plugin service, with which it says what it is and takes its grants, and
// the service of its kind, from api/dispatchyard/plugin. Main does all but
// the last. Package contract has the tests that every plugin of a kind must
// pass, and package plugintest starts a program as the broker does, to run
// them.
package plugin

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/signal"
	"strings"
	"sync/atomic"
	"syscall"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/status"

	pluginv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/plugin/v1"
	"github.com/marcelomatao/dispatchyard/internal/plugins"
)

// EnvSocket names the environment variable that holds the path of the
// socket the broker gives a plugin.
const EnvSocket = plugins.EnvSocket

// Grants are what an admin granted a plugin, by the name of the need: a
// setting's or a network address's value, and a secret's own value, not the
// file it is in. An optional need that was not granted is absent.
type Grants map[string]string

// Plugin is a plugin's program.
type Plugin struct {
	// Manifest is the program's manifest, as it ships beside it: embed the
	// file, so that the two never differ.
	Manifest []byte
	// Configure takes the grants, once the broker checked that every need
	// has one. Its error tells the admin which grant is wrong, and must not
	// hold a secret. The broker calls nothing else before it returns nil.
	Configure func(ctx context.Context, g Grants) error
	// Register registers the service of the plugin's kind on s.
	Register func(s grpc.ServiceRegistrar)
}

// Main runs p as the broker started it, until the broker stops it, and then
// exits the process.
func Main(p Plugin) {
	os.Exit(run(p))
}

func run(p Plugin) int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	path := os.Getenv(EnvSocket)
	if path == "" {
		fmt.Fprintln(os.Stderr, "a plugin that the Dispatchyard broker starts: "+EnvSocket+" is not set")
		return 2
	}
	if err := Serve(ctx, path, p); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}

// Serve serves p on the unix socket at path until ctx ends, then stops once
// the calls under way are done. A call that panics is answered Internal, and
// what it panicked with goes to standard error, which the broker logs.
func Serve(ctx context.Context, path string, p Plugin) error {
	m, err := plugins.ParseManifest(p.Manifest)
	if err != nil {
		return err
	}
	if p.Configure == nil || p.Register == nil {
		return errors.New("plugin: Configure and Register must be set")
	}
	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "unix", path)
	if err != nil {
		return err
	}
	b := &base{manifest: m, configure: p.Configure}
	s := grpc.NewServer(append(plugins.ServerOptions(),
		grpc.ChainUnaryInterceptor(func(ctx context.Context, req any, info *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
			if err := b.ready(info.FullMethod); err != nil {
				return nil, err
			}
			return next(ctx, req)
		}),
		grpc.ChainStreamInterceptor(func(srv any, ss grpc.ServerStream, info *grpc.StreamServerInfo, next grpc.StreamHandler) error {
			if err := b.ready(info.FullMethod); err != nil {
				return err
			}
			return next(srv, ss)
		}))...)
	healthpb.RegisterHealthServer(s, health.NewServer())
	pluginv1.RegisterPluginServer(s, b)
	p.Register(s)
	stop := context.AfterFunc(ctx, s.GracefulStop)
	defer stop()
	return s.Serve(ln)
}

// base serves the Plugin service.
type base struct {
	pluginv1.UnimplementedPluginServer
	manifest   plugins.Manifest
	configure  func(context.Context, Grants) error
	configured atomic.Bool
}

// ready refuses a call of the kind's service before the plugin is
// configured.
func (b *base) ready(method string) error {
	if b.configured.Load() || strings.HasPrefix(method, "/"+pluginv1.Plugin_ServiceDesc.ServiceName+"/") ||
		strings.HasPrefix(method, "/"+healthpb.Health_ServiceDesc.ServiceName+"/") {
		return nil
	}
	return status.Errorf(codes.FailedPrecondition, "%s: not configured", b.manifest.Name)
}

func (b *base) Describe(context.Context, *pluginv1.DescribeRequest) (*pluginv1.DescribeResponse, error) {
	return &pluginv1.DescribeResponse{Name: b.manifest.Name, Kind: b.manifest.Kind, Version: b.manifest.Version}, nil
}

func (b *base) Configure(ctx context.Context, r *pluginv1.ConfigureRequest) (*pluginv1.ConfigureResponse, error) {
	g := Grants{}
	for _, gr := range r.GetGrants() {
		g[gr.GetNeed()] = gr.GetValue()
	}
	for _, n := range b.manifest.Needs {
		if _, ok := g[n.Name]; !ok && !n.Optional {
			return nil, status.Errorf(codes.InvalidArgument, "%s: %s was not granted", b.manifest.Name, n.Name)
		}
	}
	if err := b.configure(ctx, g); err != nil {
		return nil, status.Errorf(codes.InvalidArgument, "%s: %v", b.manifest.Name, err)
	}
	b.configured.Store(true)
	return &pluginv1.ConfigureResponse{}, nil
}
