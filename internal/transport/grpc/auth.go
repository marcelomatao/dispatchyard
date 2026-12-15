package grpctransport

import (
	"context"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Authenticator checks the caller of every call before it runs. It is the hook
// sign-in plugs into.
type Authenticator interface {
	// Authenticate returns the context the call runs with, which may carry the
	// caller's identity, or an error to refuse the call. method is the call's
	// full gRPC name, such as /dispatchyard.admin.v1.AdminService/Health.
	Authenticate(ctx context.Context, method string) (context.Context, error)
}

// AllowAllUntilSignIn lets every call through without checking anything. It
// stands in for sign-in only until phase 1 builds it, and is acceptable only
// because the server listens on loopback addresses.
type AllowAllUntilSignIn struct{}

var _ Authenticator = AllowAllUntilSignIn{}

// Authenticate returns ctx unchanged.
func (AllowAllUntilSignIn) Authenticate(ctx context.Context, _ string) (context.Context, error) {
	return ctx, nil
}

// errSignIn is what a refused caller sees. The authenticator's own reason is
// not passed on, since it may describe the server's accounts.
var errSignIn = status.Error(codes.Unauthenticated, "sign-in required")

// UnaryAuthInterceptor refuses a unary call with Unauthenticated when auth
// returns an error, and otherwise runs it with the context auth returns.
func UnaryAuthInterceptor(auth Authenticator) grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo,
		handler grpc.UnaryHandler,
	) (any, error) {
		ctx, err := auth.Authenticate(ctx, info.FullMethod)
		if err != nil {
			return nil, errSignIn
		}
		return handler(ctx, req)
	}
}

// StreamAuthInterceptor does for streaming calls what UnaryAuthInterceptor
// does for unary ones.
func StreamAuthInterceptor(auth Authenticator) grpc.StreamServerInterceptor {
	return func(srv any, ss grpc.ServerStream, info *grpc.StreamServerInfo,
		handler grpc.StreamHandler,
	) error {
		ctx, err := auth.Authenticate(ss.Context(), info.FullMethod)
		if err != nil {
			return errSignIn
		}
		return handler(srv, contextStream{ServerStream: ss, ctx: ctx})
	}
}

// contextStream is a server stream with its context replaced.
type contextStream struct {
	grpc.ServerStream
	ctx context.Context
}

// Context returns the stream's replaced context.
func (s contextStream) Context() context.Context { return s.ctx }
