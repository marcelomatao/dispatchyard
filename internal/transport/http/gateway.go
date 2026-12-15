// Package httptransport serves Dispatchyard's admin API as JSON over HTTP. It
// is a thin gateway: each route becomes a call on a gRPC connection to the
// admin API's gRPC server, so every call passes the same sign-in check and
// the gateway holds no logic of its own.
package httptransport

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"github.com/grpc-ecosystem/grpc-gateway/v2/runtime"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/encoding/protojson"

	adminv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/admin/v1"
	"github.com/marcelomatao/dispatchyard/internal/observe"
)

// The HTTP server's limits. Admin calls are small and quick.
const (
	maxBodyBytes      = 1 << 20
	maxHeaderBytes    = 64 << 10
	readHeaderTimeout = 5 * time.Second
	readTimeout       = 10 * time.Second
	writeTimeout      = 30 * time.Second
	idleTimeout       = 2 * time.Minute
)

// NewHandler returns the JSON gateway for the admin API, which sends each
// call on conn. The routes are those in admin_http.yaml. A JSON request body
// with a field the API does not have is refused rather than ignored. Each
// request is recorded with rec, named by its route; a nil rec records
// nothing. For the gRPC call's span to join the request's trace, conn must
// carry trace context, as grpctransport.UnaryTraceClientInterceptor does.
func NewHandler(ctx context.Context, conn grpc.ClientConnInterface, rec *observe.Requests) (http.Handler, error) {
	mux := runtime.NewServeMux(
		runtime.WithMiddlewares(routeMiddleware),
		runtime.WithMarshalerOption(runtime.MIMEWildcard, &runtime.JSONPb{
			MarshalOptions:   protojson.MarshalOptions{EmitUnpopulated: true},
			UnmarshalOptions: protojson.UnmarshalOptions{DiscardUnknown: false},
		}),
	)
	client := adminv1.NewAdminServiceClient(conn)
	if err := adminv1.RegisterAdminServiceHandlerClient(ctx, mux, client); err != nil {
		return nil, fmt.Errorf("register admin routes: %w", err)
	}
	return observeHandler(rec, mux), nil
}

// NewServer returns an HTTP server for h with read, write and idle timeouts,
// a header size limit and a 1 MiB request body limit.
func NewServer(h http.Handler) *http.Server {
	return &http.Server{
		Handler:           http.MaxBytesHandler(h, maxBodyBytes),
		ReadHeaderTimeout: readHeaderTimeout,
		ReadTimeout:       readTimeout,
		WriteTimeout:      writeTimeout,
		IdleTimeout:       idleTimeout,
		MaxHeaderBytes:    maxHeaderBytes,
	}
}
