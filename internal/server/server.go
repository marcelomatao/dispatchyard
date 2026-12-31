// Package server runs a broker's listeners: the admin API over gRPC, also on
// a Unix socket only the owner's account can open, its JSON gateway over
// HTTP, the Prometheus metrics page, and MCP for agents on another such
// socket in local mode or over HTTPS in cluster mode. It wires the transports together and owns
// their start and clean stop; it holds no domain logic.
package server

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"sync"
	"time"

	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/identity/local"
	"github.com/marcelomatao/dispatchyard/internal/observe"
	grpctransport "github.com/marcelomatao/dispatchyard/internal/transport/grpc"
	httptransport "github.com/marcelomatao/dispatchyard/internal/transport/http"
	mcptransport "github.com/marcelomatao/dispatchyard/internal/transport/mcp"
)

// shutdownTimeout bounds how long running calls may take to finish at stop.
const shutdownTimeout = 10 * time.Second

// ErrNotLoopback is returned for a listen address that is not on loopback.
// Until sign-in and TLS are built, the listeners may only be reached from
// this machine.
var ErrNotLoopback = errors.New("not a loopback address")

var errNoAuthenticator = errors.New("server: no authenticator")

// Config configures Run.
type Config struct {
	// GRPCAddr and HTTPAddr are the loopback host:port pairs to listen on;
	// port 0 picks a free port.
	GRPCAddr string
	HTTPAddr string
	// MetricsAddr is the loopback host:port for the Prometheus metrics page,
	// /metrics. Empty serves no metrics page.
	MetricsAddr string
	// SocketPath, when set, is a Unix socket the admin API is served on as
	// well, to processes of the server's own user only (see Listen in
	// identity/local). Empty serves no socket.
	SocketPath string
	// MCPSocketPath, when set, is a Unix socket the MCP tools are served on,
	// over streamable HTTP at /mcp, to processes of the server's own user
	// only, with the same checks as SocketPath. It is a socket of its own
	// because the admin socket speaks gRPC. The event stream, /events/v1,
	// is served there too, to callers Authenticator names. Empty serves
	// neither.
	MCPSocketPath string
	// Version is the running binary's version.
	Version string
	// Customer is the install's one customer, mcptransport.LocalCustomer
	// when empty.
	Customer eventlog.CustomerID
	// Sessions configures agents' sessions on the MCP socket: the log they
	// are recorded in, in the local customer, and their sweeper.
	Sessions AgentSessions
	// Checkpoints configures the signed checkpoints of Sessions.Store's
	// logs, counted on the metrics page.
	Checkpoints Checkpoints
	// Authenticator checks every admin API call. It is required.
	Authenticator grpctransport.Authenticator
	// Logger receives the server's own log lines and one per request. Nil
	// discards them. Build it with observe.NewLogger, so secrets are masked.
	Logger *slog.Logger
	// TracerProvider makes the request spans. Nil means an OpenTelemetry SDK
	// provider with no exporter, which Run logs at start.
	TracerProvider trace.TracerProvider
	// Machine is the computer the broker runs on, when its room is to be
	// reported and leases on it started here, with no node agent.
	Machine *ThisMachine
	// Ready, when set, is called with the bound addresses once both
	// listeners are open.
	Ready func(Addrs)
}

// Addrs are the addresses a running server listens on.
type Addrs struct {
	GRPC string
	HTTP string
	// Metrics is empty when there is no metrics page.
	Metrics string
	// Socket is empty when there is no socket.
	Socket string
	// MCPSocket is empty when there is no MCP socket.
	MCPSocket string
}

// CheckLoopback returns nil when addr is host:port with host a loopback IP
// address or "localhost", and an error wrapping ErrNotLoopback otherwise.
func CheckLoopback(addr string) error {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("address %q: %w: %w", addr, ErrNotLoopback, err)
	}
	if host == "localhost" {
		return nil
	}
	if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
		return nil
	}
	return fmt.Errorf("address %q: %w", addr, ErrNotLoopback)
}

// Run serves the admin API on cfg.GRPCAddr and, when cfg.SocketPath is set,
// on that socket, its JSON gateway on cfg.HTTPAddr and, when cfg.MetricsAddr
// is set, the metrics page until ctx is done, then stops them all, letting running calls finish for up to ten
// seconds. Every request is traced, logged and counted. It returns nil after
// a clean stop.
func Run(ctx context.Context, cfg Config) error {
	if err := check(cfg); err != nil {
		return err
	}
	log := cfg.Logger
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	tp := cfg.TracerProvider
	var ownTP *sdktrace.TracerProvider
	if tp == nil {
		// Spans get trace ids for the log lines but go nowhere until an
		// exporter is configured.
		ownTP = sdktrace.NewTracerProvider()
		tp = ownTP
		log.InfoContext(ctx, "tracing with no trace exporter configured: "+
			"spans are not exported, and log lines carry their trace ids")
	}
	reg := observe.NewRegistry()
	requests, err := observe.NewRequests(observe.Options{
		Logger: log, TracerProvider: tp, Registerer: reg,
	})
	if err != nil {
		return err
	}
	backend, err := cfg.Sessions.adminBackend([]eventlog.CustomerID{cfg.customer()}, nil)
	if err != nil {
		return err
	}
	grpcSrv, err := grpctransport.New(grpctransport.Options{
		Version: cfg.Version, Authenticator: cfg.Authenticator, Requests: requests,
		Backend: backend, Logger: log,
	})
	if err != nil {
		return err
	}
	counted, err := observe.NewCheckpoints(reg)
	if err != nil {
		return err
	}
	stopCheckpoints, err := cfg.Checkpoints.start(ctx, checkpointDeps{
		log: cfg.Sessions.Store, clock: cfg.Sessions.Clock, customers: backend.Customers,
		metrics: counted, logger: log,
	})
	if err != nil {
		return err
	}
	// Deferred before the sweeper, so it runs after it and after the
	// listeners close: the final checkpoints then cover every event.
	defer stopCheckpoints()

	lis, err := listen(ctx, cfg, log)
	if err != nil {
		return err
	}
	// The gateway calls the gRPC server over loopback, so every JSON call
	// passes the same interceptors as a gRPC call, in the same trace.
	conn, err := grpc.NewClient(lis.grpc.Addr().String(),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithUnaryInterceptor(grpctransport.UnaryTraceClientInterceptor()),
		grpc.WithStreamInterceptor(grpctransport.StreamTraceClientInterceptor()))
	if err != nil {
		return errors.Join(fmt.Errorf("connect the gateway: %w", err), lis.close())
	}
	gateway, err := httptransport.NewHandler(ctx, conn, requests)
	if err != nil {
		return errors.Join(err, conn.Close(), lis.close())
	}
	httpSrvs := []*http.Server{httptransport.NewServer(gateway)}
	httpLis := []net.Listener{lis.http}
	if lis.mcpSocket != nil {
		cfg.Sessions.Policy = cfg.Machine.only(cfg.Sessions.Policy)
		mcpSrv, err := mcptransport.NewServer(cfg.Sessions.mcpOptions(cfg.Version, log))
		if err != nil {
			return errors.Join(err, conn.Close(), lis.close())
		}
		stopSweeper := cfg.Sessions.startSweeper(ctx, []eventlog.CustomerID{cfg.customer()}, log)
		defer stopSweeper()
		here := cfg.Sessions.here(cfg.Machine)
		stopReports := cfg.Machine.report(ctx, cfg.customer(), cfg.Sessions, log)
		defer stopReports()
		stopEraser := cfg.Sessions.startEraser(ctx, backend.Customers, nil, log)
		defer stopEraser()
		// The event stream is served on the MCP socket, the one HTTP
		// listener that knows who is calling: the admin API's
		// authenticator names its callers by the socket's peer.
		events := httptransport.NewEventsHandler(httptransport.EventsOptions{
			Log: cfg.Sessions.Store, Customers: backend.Customers, Logger: log,
		})
		api := httptransport.NewAPIHandler(httptransport.Caller{
			Auth: cfg.Authenticator, Peer: mcptransport.SocketPeer,
		}, events)
		sock := mcptransport.NewSocketServer(mcpSrv, mcptransport.SocketOptions{
			Customer: cfg.customer(), Logger: log, AnswerKeys: cfg.Sessions.answerKeys(), Starter: cfg.Sessions.starter(),
			Stepper: cfg.Sessions.stepper(log), Here: here,
			Routes: map[string]http.Handler{"GET " + httptransport.EventsPath: api},
		})
		sock.RegisterOnShutdown(events.Close)
		httpSrvs = append(httpSrvs, sock)
		httpLis = append(httpLis, lis.mcpSocket)
	}
	if lis.metrics != nil {
		mux := http.NewServeMux()
		mux.Handle("GET /metrics", observe.MetricsHandler(reg))
		httpSrvs = append(httpSrvs, httptransport.NewServer(mux))
		httpLis = append(httpLis, lis.metrics)
	}

	var wg sync.WaitGroup
	grpcLis := []net.Listener{lis.grpc}
	if lis.socket != nil {
		grpcLis = append(grpcLis, lis.socket)
	}
	// One slot per listener, so no failing listener blocks.
	serveErr := make(chan error, len(grpcLis)+len(httpLis))
	for _, l := range grpcLis {
		wg.Go(func() {
			if err := grpcSrv.Serve(l); err != nil {
				serveErr <- fmt.Errorf("serve grpc on %s: %w", l.Addr(), err)
			}
		})
	}
	for i, srv := range httpSrvs {
		wg.Go(func() {
			if err := srv.Serve(httpLis[i]); !errors.Is(err, http.ErrServerClosed) {
				serveErr <- fmt.Errorf("serve http: %w", err)
			}
		})
	}

	addrs := lis.addrs()
	log.InfoContext(ctx, "listening", "grpc_addr", addrs.GRPC, "http_addr", addrs.HTTP,
		"metrics_addr", addrs.Metrics, "socket", addrs.Socket, "mcp_socket", addrs.MCPSocket)
	if cfg.Ready != nil {
		cfg.Ready(addrs)
	}

	var failed error
	select {
	case <-ctx.Done():
	case failed = <-serveErr:
	}
	log.InfoContext(ctx, "stopping")
	stopCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), shutdownTimeout)
	defer cancel()
	errs := []error{failed}
	for _, srv := range httpSrvs {
		errs = append(errs, srv.Shutdown(stopCtx))
	}
	grpcSrv.Shutdown(stopCtx)
	errs = append(errs, conn.Close())
	if ownTP != nil {
		errs = append(errs, ownTP.Shutdown(stopCtx))
	}
	wg.Wait()
	close(serveErr)
	for err := range serveErr {
		errs = append(errs, err)
	}
	if err := errors.Join(errs...); err != nil {
		return err
	}
	log.InfoContext(ctx, "stopped")
	return nil
}

// listeners are Run's open listeners; metrics, socket and mcpSocket are
// nil when there is none.
type listeners struct {
	grpc, http, metrics, socket, mcpSocket net.Listener
}

// listen opens the listeners cfg names, or none. The sockets open first, so
// a socket path that is not private opens no port.
func listen(ctx context.Context, cfg Config, log *slog.Logger) (*listeners, error) {
	var lc net.ListenConfig
	l := &listeners{}
	if cfg.SocketPath != "" {
		sock, err := local.Listen(ctx, cfg.SocketPath, local.Options{Logger: log})
		if err != nil {
			return nil, fmt.Errorf("listen on the socket: %w", err)
		}
		l.socket = sock
	}
	if cfg.MCPSocketPath != "" {
		sock, err := local.Listen(ctx, cfg.MCPSocketPath, local.Options{Logger: log})
		if err != nil {
			return nil, errors.Join(fmt.Errorf("listen on the MCP socket: %w", err), l.close())
		}
		l.mcpSocket = sock
	}
	var err error
	if l.grpc, err = lc.Listen(ctx, "tcp", cfg.GRPCAddr); err != nil {
		return nil, errors.Join(fmt.Errorf("listen for grpc: %w", err), l.close())
	}
	if l.http, err = lc.Listen(ctx, "tcp", cfg.HTTPAddr); err != nil {
		return nil, errors.Join(fmt.Errorf("listen for http: %w", err), l.close())
	}
	if cfg.MetricsAddr == "" {
		return l, nil
	}
	if l.metrics, err = lc.Listen(ctx, "tcp", cfg.MetricsAddr); err != nil {
		return nil, errors.Join(fmt.Errorf("listen for metrics: %w", err), l.close())
	}
	return l, nil
}

// close closes the open listeners.
func (l *listeners) close() error {
	var errs []error
	for _, lis := range []net.Listener{l.grpc, l.http, l.metrics, l.socket, l.mcpSocket} {
		if lis != nil {
			errs = append(errs, lis.Close())
		}
	}
	return errors.Join(errs...)
}

func (l *listeners) addrs() Addrs {
	a := Addrs{GRPC: l.grpc.Addr().String(), HTTP: l.http.Addr().String()}
	if l.metrics != nil {
		a.Metrics = l.metrics.Addr().String()
	}
	if l.socket != nil {
		a.Socket = l.socket.Addr().String()
	}
	if l.mcpSocket != nil {
		a.MCPSocket = l.mcpSocket.Addr().String()
	}
	return a
}

func (cfg Config) customer() eventlog.CustomerID {
	return cmp.Or(cfg.Customer, mcptransport.LocalCustomer)
}

func check(cfg Config) error {
	if cfg.Authenticator == nil {
		return errNoAuthenticator
	}
	if err := CheckLoopback(cfg.GRPCAddr); err != nil {
		return fmt.Errorf("grpc %w", err)
	}
	if err := CheckLoopback(cfg.HTTPAddr); err != nil {
		return fmt.Errorf("http %w", err)
	}
	if cfg.MetricsAddr == "" {
		return nil
	}
	if err := CheckLoopback(cfg.MetricsAddr); err != nil {
		return fmt.Errorf("metrics %w", err)
	}
	return nil
}
