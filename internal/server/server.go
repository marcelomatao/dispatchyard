// Package server runs a broker's network listeners: the admin API over gRPC
// and its JSON gateway over HTTP. It wires the transports together and owns
// their start and clean stop; it holds no domain logic.
package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"sync"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	grpctransport "github.com/marcelomatao/dispatchyard/internal/transport/grpc"
	httptransport "github.com/marcelomatao/dispatchyard/internal/transport/http"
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
	// Version is the running binary's version.
	Version string
	// Authenticator checks every admin API call. It is required.
	Authenticator grpctransport.Authenticator
	// Logger receives the server's own log lines. Nil discards them.
	Logger *slog.Logger
	// Ready, when set, is called with the bound addresses once both
	// listeners are open.
	Ready func(Addrs)
}

// Addrs are the addresses a running server listens on.
type Addrs struct {
	GRPC string
	HTTP string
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

// Run serves the admin API on cfg.GRPCAddr and its JSON gateway on
// cfg.HTTPAddr until ctx is done, then stops both, letting running calls
// finish for up to ten seconds. It returns nil after a clean stop.
func Run(ctx context.Context, cfg Config) error {
	if err := check(cfg); err != nil {
		return err
	}
	log := cfg.Logger
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	grpcSrv, err := grpctransport.New(grpctransport.Options{
		Version: cfg.Version, Authenticator: cfg.Authenticator,
	})
	if err != nil {
		return err
	}

	var lc net.ListenConfig
	grpcLis, err := lc.Listen(ctx, "tcp", cfg.GRPCAddr)
	if err != nil {
		return fmt.Errorf("listen for grpc: %w", err)
	}
	httpLis, err := lc.Listen(ctx, "tcp", cfg.HTTPAddr)
	if err != nil {
		return errors.Join(fmt.Errorf("listen for http: %w", err), grpcLis.Close())
	}
	// The gateway calls the gRPC server over loopback, so every JSON call
	// passes the same interceptors as a gRPC call.
	conn, err := grpc.NewClient(grpcLis.Addr().String(),
		grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return errors.Join(fmt.Errorf("connect the gateway: %w", err),
			grpcLis.Close(), httpLis.Close())
	}
	gateway, err := httptransport.NewHandler(ctx, conn, nil)
	if err != nil {
		return errors.Join(err, conn.Close(), grpcLis.Close(), httpLis.Close())
	}
	httpSrv := httptransport.NewServer(gateway)

	var wg sync.WaitGroup
	serveErr := make(chan error, 2) // one slot per listener, so neither blocks
	wg.Go(func() {
		if err := grpcSrv.Serve(grpcLis); err != nil {
			serveErr <- fmt.Errorf("serve grpc: %w", err)
		}
	})
	wg.Go(func() {
		if err := httpSrv.Serve(httpLis); !errors.Is(err, http.ErrServerClosed) {
			serveErr <- fmt.Errorf("serve http: %w", err)
		}
	})

	addrs := Addrs{GRPC: grpcLis.Addr().String(), HTTP: httpLis.Addr().String()}
	log.InfoContext(ctx, "listening", "grpc_addr", addrs.GRPC, "http_addr", addrs.HTTP)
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
	stopErr := httpSrv.Shutdown(stopCtx)
	grpcSrv.Shutdown(stopCtx)
	closeErr := conn.Close()
	wg.Wait()
	close(serveErr)
	errs := []error{failed, stopErr, closeErr}
	for err := range serveErr {
		errs = append(errs, err)
	}
	if err := errors.Join(errs...); err != nil {
		return err
	}
	log.InfoContext(ctx, "stopped")
	return nil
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
	return nil
}
