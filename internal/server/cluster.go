package server

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"slices"
	"sync"

	"github.com/marcelomatao/dispatchyard/internal/config"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/identity/agent"
	"github.com/marcelomatao/dispatchyard/internal/identity/oidc"
	"github.com/marcelomatao/dispatchyard/internal/identity/role"
	grpctransport "github.com/marcelomatao/dispatchyard/internal/transport/grpc"
	httptransport "github.com/marcelomatao/dispatchyard/internal/transport/http"
	mcptransport "github.com/marcelomatao/dispatchyard/internal/transport/mcp"
)

// ClusterConfig configures RunCluster.
type ClusterConfig struct {
	// Listen is the host:port to serve HTTPS on; port 0 picks a free port.
	Listen string
	// Listener, when set, is served on instead of opening Listen, and is
	// closed when RunCluster returns. It lets a caller that must name the
	// address before the broker starts hold the port from the moment it
	// picks it.
	Listener net.Listener
	// TLSCertFile and TLSKeyFile are the PEM files of the certificate and
	// its private key.
	TLSCertFile string
	TLSKeyFile  string
	// SignIn configures people's sign-in. Its Logger is set to Logger.
	SignIn oidc.Config
	// Roles gives signed-in people their roles from their groups. The zero
	// Mapping gives no one a role, so only the sign-in pages open.
	Roles role.Mapping
	// Agents configures the MCP endpoint's guard: the canonical resource
	// URL, whose path the endpoint is served at, the authorization servers
	// whose tokens it accepts and the registered agents. It is required.
	// Its Logger is set to Logger.
	Agents agent.Config
	// Sessions configures agents' sessions: the log they are recorded in,
	// each in its agent's customer, and their sweeper, which sweeps the
	// customers of the registered agents.
	Sessions AgentSessions
	// Checkpoints configures the signed checkpoints of Sessions.Store's
	// logs.
	Checkpoints Checkpoints
	// Leading says which of the cluster's brokers runs the sweeper and
	// takes the checkpoints. The zero Leading means this one does.
	Leading Leading
	// Machines configures the port machines join on. The zero Machines
	// serves none.
	Machines Machines
	// Metrics is the host:port to serve the Prometheus metrics page on,
	// /metrics, over plain HTTP. It names no customer, agent or person. Empty
	// serves none.
	Metrics string
	// Version is the running binary's version.
	Version string
	// Logger receives the server's log lines. Nil discards them. Build it
	// with observe.NewLogger, so secrets are masked.
	Logger *slog.Logger
	// Ready, when set, is called with the bound address once the listener
	// is open.
	Ready func(addr string)
}

// RunCluster serves the pages people use in cluster mode, kept up to date
// by the board's live route, the admin API,
// over gRPC and as JSON under /v1/, the event stream at /events/v1, with
// the admin API's sign-in, and the MCP tools to agents, over
// HTTPS, TLS 1.3 only, on cfg.Listener or cfg.Listen until ctx is done, then stops, letting
// running requests finish for up to ten seconds. Every page but sign-in
// needs a signed-in person with a role that opens it; every admin call but
// Health a person's ID token from the sign-in provider, issued to the
// broker's client id and not expired, as its bearer token, with a role
// that allows the call; and every MCP request a registered agent's access
// token for the broker's resource. It returns nil after a clean stop.
func RunCluster(ctx context.Context, cfg ClusterConfig) error {
	if cfg.Listener != nil {
		// Closed however RunCluster returns; closing it after the server
		// has is harmless.
		defer func() { _ = cfg.Listener.Close() }()
	} else if cfg.Listen == "" {
		return errors.New("server: no listen address")
	}
	if cfg.Agents.Resource == "" {
		return errors.New("server: no MCP resource: cluster mode serves the MCP tools to " +
			"agents only behind their access tokens; set mcp_resource, agent_auth_servers " +
			"and agents_file")
	}
	cert, err := tls.LoadX509KeyPair(cfg.TLSCertFile, cfg.TLSKeyFile)
	if err != nil {
		return fmt.Errorf("server: load the TLS certificate and key: %w", err)
	}
	log := cfg.Logger
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	agents := cfg.Agents
	agents.Logger = log
	guard, err := agent.New(agents)
	if err != nil {
		return fmt.Errorf("server: set up agents' tokens for MCP: %w", err)
	}
	mcpSrv, err := mcptransport.NewServer(cfg.Sessions.mcpOptions(cfg.Version, log))
	if err != nil {
		return fmt.Errorf("server: %w", err)
	}
	mcpHandler, err := mcptransport.NewHTTPSHandler(mcpSrv, guard, mcptransport.HTTPSOptions{
		Logger: log, AnswerKeys: cfg.Sessions.answerKeys(), Starter: cfg.Sessions.starter(),
		Stepper: cfg.Sessions.stepper(log),
	})
	if err != nil {
		return fmt.Errorf("server: %w", err)
	}
	signIn := cfg.SignIn
	signIn.Logger = log
	auth, err := oidc.New(ctx, signIn)
	if err != nil {
		return fmt.Errorf("server: set up sign-in: %w", err)
	}

	// The admin API and the board read and change the same services.
	backend, err := cfg.Sessions.adminBackend(agentCustomers(agents.Agents), registeredIn(agents.Agents))
	if err != nil {
		return fmt.Errorf("server: set up the admin API: %w", err)
	}
	metrics, err := startClusterMetrics(ctx, cfg.Metrics, log)
	if err != nil {
		return err
	}
	defer metrics.stop()
	admin, err := newClusterAdmin(ctx, cfg, auth, backend, metrics.requests, log)
	if err != nil {
		return fmt.Errorf("server: set up the admin API: %w", err)
	}
	stopAdmin := func() error {
		stopCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), shutdownTimeout)
		defer cancel()
		return admin.stop(stopCtx)
	}

	// The event stream signs its callers in as the admin API does, by
	// their ID tokens. The board's live route runs on it too, for people
	// signed in to the pages, so its streams share the bound on each
	// person's open streams and end at shutdown.
	events := httptransport.NewEventsHandler(httptransport.EventsOptions{
		Log: cfg.Sessions.Store, Customers: admin.customers, Logger: log,
	})
	bearer := httptransport.Caller{Auth: grpctransport.Bearer{Tokens: auth, Roles: cfg.Roles}}
	machines, err := cfg.Machines.start(ctx, cfg.Sessions.Store, cert, cfg.Sessions.Clock, cfg.Sessions.Policy, log)
	if err != nil {
		return errors.Join(err, stopAdmin())
	}
	stopAdminAndMachines := func() error {
		stopCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), shutdownTimeout)
		defer cancel()
		return errors.Join(machines.stop(stopCtx), stopAdmin())
	}
	board := boardOf(backend, cfg.Sessions, log)
	if machines.joins != nil {
		board.Joins = machines.joins
	}
	mux := http.NewServeMux()
	mux.Handle("/", httptransport.NewWebHandler(auth, cfg.Roles, board,
		httptransport.WithEvents(bearer, events), httptransport.WithLive(events)))
	for _, p := range mcpHandler.Paths() {
		mux.Handle(p, mcpHandler)
	}
	srv := httptransport.NewServer(admin.route(mux, metrics.requests))
	srv.RegisterOnShutdown(func() { mcptransport.CloseSessions(mcpSrv) })
	srv.RegisterOnShutdown(events.Close)
	srv.TLSConfig = &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{cert}}
	// TLS handshake errors and the like go to the JSON log, not stderr.
	srv.ErrorLog = slog.NewLogLogger(log.Handler(), slog.LevelWarn)
	if err := cfg.Checkpoints.check(); err != nil {
		return errors.Join(err, stopAdminAndMachines())
	}
	// The leader runs the sweeper, finishes removals and takes the
	// checkpoints. Stopped once the listener closes, so the final checkpoints
	// cover every event.
	stopLeading, err := cfg.Leading.start(ctx, cfg.Sessions.Store, log, func(ctx context.Context, store eventlog.Store) {
		metrics.leading(true)
		defer metrics.leading(false)
		sessions := cfg.Sessions
		sessions.Store = store
		stopCheckpoints, err := cfg.Checkpoints.start(ctx, checkpointDeps{
			log: store, clock: cfg.Sessions.Clock, customers: backend.Customers, metrics: metrics.checkpoints, logger: log,
		})
		if err != nil {
			log.ErrorContext(ctx, "start the checkpoints", "err", err)
			stopCheckpoints = func() {}
		}
		stopSweeper := sessions.startSweeper(ctx, agentCustomers(agents.Agents), log)
		stopEraser := sessions.startEraser(ctx, backend.Customers, nil, log)
		<-ctx.Done()
		stopEraser()
		stopSweeper()
		stopCheckpoints()
	})
	if err != nil {
		return errors.Join(err, stopAdminAndMachines())
	}
	defer stopLeading()
	lis := cfg.Listener
	if lis == nil {
		var lc net.ListenConfig
		if lis, err = lc.Listen(ctx, "tcp", cfg.Listen); err != nil {
			return errors.Join(fmt.Errorf("server: listen for https: %w", err), stopAdminAndMachines())
		}
	}

	var wg sync.WaitGroup
	serveErr := make(chan error, 1)
	wg.Go(func() {
		if err := srv.ServeTLS(lis, "", ""); !errors.Is(err, http.ErrServerClosed) {
			serveErr <- fmt.Errorf("serve https: %w", err)
		}
	})
	addr := lis.Addr().String()
	log.InfoContext(ctx, "listening", "https_addr", addr, "mcp_resource", guard.Metadata().Resource())
	if cfg.Sessions.Signer == nil {
		log.WarnContext(ctx, "cluster mode has no key to sign answers with: "+
			"the admin API refuses to answer blockers")
	} else {
		log.InfoContext(ctx, "answers are signed with the broker's key", "key_id", cfg.Sessions.Signer.KeyID())
	}
	if cfg.Ready != nil {
		cfg.Ready(addr)
	}

	var failed error
	select {
	case <-ctx.Done():
	case failed = <-serveErr:
	}
	log.InfoContext(ctx, "stopping")
	stopCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), shutdownTimeout)
	defer cancel()
	err = errors.Join(failed, srv.Shutdown(stopCtx))
	wg.Wait()
	err = errors.Join(err, stopAdminAndMachines())
	close(serveErr)
	for e := range serveErr {
		err = errors.Join(err, e)
	}
	if err != nil {
		return err
	}
	log.InfoContext(ctx, "stopped")
	return nil
}

// agentCustomers returns the customers of the registered agents, once each.
func agentCustomers(agents []config.Agent) []eventlog.CustomerID {
	var out []eventlog.CustomerID
	for _, a := range agents {
		if c := eventlog.CustomerID(a.Customer); !slices.Contains(out, c) {
			out = append(out, c)
		}
	}
	return out
}
