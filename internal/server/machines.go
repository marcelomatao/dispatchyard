package server

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/identity/kubenode"
	"github.com/marcelomatao/dispatchyard/internal/identity/machine"
	"github.com/marcelomatao/dispatchyard/internal/join"
	"github.com/marcelomatao/dispatchyard/internal/lease"
	"github.com/marcelomatao/dispatchyard/internal/node"
	"github.com/marcelomatao/dispatchyard/internal/resource"
	httptransport "github.com/marcelomatao/dispatchyard/internal/transport/http"
)

// Machines configures the port machines join on, with a one-time code
// or a Kubernetes node's token, and then use their own certificates on. The zero Machines serves none,
// and no machine can join.
type Machines struct {
	// Listen is the host:port to serve machines on, over TLS 1.3 with the
	// cluster's certificate; port 0 picks a free port.
	Listen string
	// CA issues the machines' certificates and checks the ones they
	// present.
	CA *machine.CA
	// Nodes checks the tokens Kubernetes nodes' agents join with; nil
	// means that machines join with codes only.
	Nodes *kubenode.Verifier
	// Ready, when set, is called with the bound address once the listener
	// is open.
	Ready func(addr string)
}

// machines is the running machines' port: the service that makes and
// trades join codes, and how to stop it.
type machines struct {
	joins *join.Service
	stop  func(context.Context) error
}

// start opens m's listener and serves the join, renewal, report and lease
// routes on it, recording them in store, with leases sized by policy. The listener asks for client certificates but
// does not check them itself: the service checks them, and says why it
// refuses one. With no CA it serves nothing and returns no service.
func (m Machines) start(ctx context.Context, store eventlog.Store, cert tls.Certificate, clock func() time.Time,
	policy lease.Policy, log *slog.Logger,
) (machines, error) {
	none := machines{stop: func(context.Context) error { return nil }}
	if m.CA == nil {
		return none, nil
	}
	joins, err := join.NewService(store, join.Options{CA: m.CA, Nodes: m.Nodes, Log: log, Clock: clock})
	if err != nil {
		return none, fmt.Errorf("server: set up joining machines: %w", err)
	}
	var lc net.ListenConfig
	lis, err := lc.Listen(ctx, "tcp", m.Listen)
	if err != nil {
		return none, fmt.Errorf("server: listen for machines: %w", err)
	}
	// Joins and renewals check the code, the node's token or the certificate themselves;
	// reports check the certificate against the CA.
	mux := http.NewServeMux()
	mux.Handle(join.JoinPath, joins.Handler())
	mux.Handle(join.JoinNodePath, joins.Handler())
	mux.Handle(join.RenewPath, joins.Handler())
	mux.Handle(node.ReportPath, node.ReportHandler(m.CA, clock, resource.NewService(store, clock)))
	leases := node.LeasesHandler(m.CA, clock, lease.NewService(store, lease.Options{Clock: clock, Policy: policy}))
	mux.Handle(node.StartPath, leases)
	mux.Handle(node.PeakPath, leases)
	mux.Handle(node.PodsPath, node.PodsHandler(m.CA, clock, lease.NewService(store, lease.Options{Clock: clock, Policy: policy})))
	srv := httptransport.NewServer(mux)
	srv.TLSConfig = &tls.Config{
		MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{cert}, ClientAuth: tls.RequestClientCert,
	}
	srv.ErrorLog = slog.NewLogLogger(log.Handler(), slog.LevelWarn)
	done := make(chan error, 1)
	go func() {
		err := srv.ServeTLS(lis, "", "")
		if errors.Is(err, http.ErrServerClosed) {
			err = nil
		}
		done <- err
	}()
	addr := lis.Addr().String()
	log.InfoContext(ctx, "serving machines", "machines_addr", addr, "trust_domain", m.CA.TrustDomain().Name())
	if m.Ready != nil {
		m.Ready(addr)
	}
	return machines{joins: joins, stop: func(ctx context.Context) error {
		err := srv.Shutdown(ctx)
		if serr := <-done; serr != nil {
			err = errors.Join(err, fmt.Errorf("serve machines: %w", serr))
		}
		return err
	}}, nil
}
