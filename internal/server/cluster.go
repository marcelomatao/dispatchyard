package server

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"sync"

	"github.com/marcelomatao/dispatchyard/internal/identity/oidc"
	"github.com/marcelomatao/dispatchyard/internal/identity/role"
	httptransport "github.com/marcelomatao/dispatchyard/internal/transport/http"
)

// ClusterConfig configures RunCluster.
type ClusterConfig struct {
	// Listen is the host:port to serve HTTPS on; port 0 picks a free port.
	Listen string
	// TLSCertFile and TLSKeyFile are the PEM files of the certificate and
	// its private key.
	TLSCertFile string
	TLSKeyFile  string
	// SignIn configures people's sign-in. Its Logger is set to Logger.
	SignIn oidc.Config
	// Roles gives signed-in people their roles from their groups. The zero
	// Mapping gives no one a role, so only the sign-in pages open.
	Roles role.Mapping
	// Logger receives the server's log lines. Nil discards them. Build it
	// with observe.NewLogger, so secrets are masked.
	Logger *slog.Logger
	// Ready, when set, is called with the bound address once the listener
	// is open.
	Ready func(addr string)
}

// RunCluster serves the pages people use in cluster mode over HTTPS, TLS
// 1.3 only, on cfg.Listen until ctx is done, then stops, letting running
// requests finish for up to ten seconds. Every page but sign-in needs a
// signed-in person with a role that opens it. It returns nil after a clean
// stop.
//
// The admin API is not served in cluster mode yet: its calls are checked by
// role already, but it waits for agent tokens, and for a way to name the
// person behind a JSON call, before anyone can be let through.
func RunCluster(ctx context.Context, cfg ClusterConfig) error {
	if cfg.Listen == "" {
		return errors.New("server: no listen address")
	}
	cert, err := tls.LoadX509KeyPair(cfg.TLSCertFile, cfg.TLSKeyFile)
	if err != nil {
		return fmt.Errorf("server: load the TLS certificate and key: %w", err)
	}
	log := cfg.Logger
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	signIn := cfg.SignIn
	signIn.Logger = log
	auth, err := oidc.New(ctx, signIn)
	if err != nil {
		return fmt.Errorf("server: set up sign-in: %w", err)
	}

	srv := httptransport.NewServer(httptransport.NewWebHandler(auth, cfg.Roles))
	srv.TLSConfig = &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{cert}}
	// TLS handshake errors and the like go to the JSON log, not stderr.
	srv.ErrorLog = slog.NewLogLogger(log.Handler(), slog.LevelWarn)
	var lc net.ListenConfig
	lis, err := lc.Listen(ctx, "tcp", cfg.Listen)
	if err != nil {
		return fmt.Errorf("server: listen for https: %w", err)
	}

	var wg sync.WaitGroup
	serveErr := make(chan error, 1)
	wg.Go(func() {
		if err := srv.ServeTLS(lis, "", ""); !errors.Is(err, http.ErrServerClosed) {
			serveErr <- fmt.Errorf("serve https: %w", err)
		}
	})
	addr := lis.Addr().String()
	log.InfoContext(ctx, "listening", "https_addr", addr)
	log.WarnContext(ctx, "cluster mode serves only people's sign-in and a placeholder board "+
		"for now: the admin API waits for agent tokens and for people's calls to carry their sign-in")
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
