package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"

	"google.golang.org/grpc"

	"github.com/marcelomatao/dispatchyard/internal/config"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/identity/oidc"
	"github.com/marcelomatao/dispatchyard/internal/observe"
	grpctransport "github.com/marcelomatao/dispatchyard/internal/transport/grpc"
	httptransport "github.com/marcelomatao/dispatchyard/internal/transport/http"
)

// clusterAdmin is the admin API in cluster mode, served on the HTTPS
// listener beside the pages: gRPC calls go to the gRPC server itself, JSON
// calls under /v1/ to the gateway, which sends them to it over a pipe in
// memory. Either way the caller is the person whose ID token, from the
// people's sign-in provider, is the call's bearer token; a cookie from the
// web sign-in is never read, so a page on another site cannot make a call
// in a signed-in person's name.
type clusterAdmin struct {
	grpc    *grpctransport.Server
	gateway http.Handler
	conn    *grpc.ClientConn
	served  <-chan error
	// customers are the customers the admin API knows, which the event
	// stream's callers may follow; nil without a log.
	customers httptransport.StreamCustomers
}

// newClusterAdmin sets up the admin API on backend's services, with
// people named by auth's ID tokens and given roles by cfg.Roles. Stop it
// with stop.
func newClusterAdmin(ctx context.Context, cfg ClusterConfig, auth *oidc.Auth, backend grpctransport.Backend,
	requests *observe.Requests, log *slog.Logger,
) (*clusterAdmin, error) {
	srv, err := grpctransport.New(grpctransport.Options{
		Version: cfg.Version, Authenticator: grpctransport.Bearer{Tokens: auth, Roles: cfg.Roles},
		Backend: backend, Requests: requests, Logger: log,
	})
	if err != nil {
		return nil, err
	}
	conn, served, err := srv.Pipe()
	if err != nil {
		return nil, err
	}
	a := &clusterAdmin{grpc: srv, conn: conn, served: served, customers: backend.Customers}
	if a.gateway, err = httptransport.NewHandler(ctx, conn, nil); err != nil {
		return nil, errors.Join(err, a.stop(ctx))
	}
	return a, nil
}

// route returns next with the admin API in front: gRPC calls, which are
// HTTP/2 with a gRPC content type, and the JSON routes under /v1/. It counts
// the others with requests, as the gRPC server does its own.
func (a *clusterAdmin) route(next *http.ServeMux, requests *observe.Requests) http.Handler {
	next.Handle("/v1/", a.gateway)
	counted := httptransport.Observed(requests, next)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ProtoMajor == 2 && strings.HasPrefix(r.Header.Get("Content-Type"), "application/grpc") {
			a.grpc.ServeHTTP(w, r)
			return
		}
		counted.ServeHTTP(w, r)
	})
}

// stop stops the gRPC server, letting running calls finish until ctx is
// done, and closes the gateway's pipe.
func (a *clusterAdmin) stop(ctx context.Context) error {
	err := a.conn.Close()
	a.grpc.Shutdown(ctx)
	if serr := <-a.served; serr != nil {
		err = errors.Join(err, fmt.Errorf("serve the admin API's pipe: %w", serr))
	}
	return err
}

// registeredIn reports whether agents name an agent of customer c.
func registeredIn(agents []config.Agent) func(eventlog.CustomerID, string) bool {
	return func(c eventlog.CustomerID, name string) bool {
		return slices.ContainsFunc(agents, func(a config.Agent) bool {
			return a.Name == name && eventlog.CustomerID(a.Customer) == c
		})
	}
}
