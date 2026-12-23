package plugins

import (
	"context"
	"fmt"
	"os"
	"runtime/debug"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// ServerOptions are what a plugin's gRPC server is made with: a call
// that panics is answered Internal, with the panic and its stack on
// standard error, which the host logs, so one bad call does not end the
// plugin and the calls under way with it.
func ServerOptions() []grpc.ServerOption {
	return []grpc.ServerOption{
		grpc.ChainUnaryInterceptor(func(ctx context.Context, req any, info *grpc.UnaryServerInfo,
			next grpc.UnaryHandler) (resp any, err error) {
			defer recovered(info.FullMethod, &err)
			return next(ctx, req)
		}),
		grpc.ChainStreamInterceptor(func(srv any, ss grpc.ServerStream, info *grpc.StreamServerInfo,
			next grpc.StreamHandler) (err error) {
			defer recovered(info.FullMethod, &err)
			return next(srv, ss)
		}),
	}
}

func recovered(method string, err *error) {
	if p := recover(); p != nil {
		fmt.Fprintf(os.Stderr, "plugin: %s panicked: %v\n%s", method, p, debug.Stack())
		*err = status.Errorf(codes.Internal, "plugin: %s failed", method)
	}
}
