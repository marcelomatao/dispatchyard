package grpctransport

import (
	"context"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/marcelomatao/dispatchyard/internal/identity/role"
)

// Authenticator checks the caller of every call that is not public before it
// runs. It is the hook sign-in plugs into.
type Authenticator interface {
	// Authenticate returns the context the call runs with, holding the
	// caller's role.Identity (see role.NewContext), or an error to refuse
	// the call. A context without an identity counts as a refusal. method
	// is the call's full gRPC name, such as
	// /dispatchyard.admin.v1.AdminService/Version.
	Authenticate(ctx context.Context, method string) (context.Context, error)
}

// Permissions gives each method, by its full gRPC name, the permission a
// caller needs for it. A method it does not name is refused to everyone.
type Permissions map[string]role.Permission

// The refusals callers see. The authenticator's own reason, and which role
// was missing, are not passed on, since they may describe the server's
// accounts.
var (
	errSignIn = status.Error(codes.Unauthenticated, "sign-in required")
	errDenied = status.Error(codes.PermissionDenied, "permission denied")
)

// UnaryAuthInterceptor lets a unary call run only when perms allows it: a
// public method runs at once; any other runs when auth names a caller whose
// roles allow the method's permission, with the context auth returned. A
// caller auth refuses or does not name gets Unauthenticated, one whose roles
// do not allow it, or who calls a method perms does not name,
// PermissionDenied.
func UnaryAuthInterceptor(auth Authenticator, perms Permissions) grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo,
		handler grpc.UnaryHandler,
	) (any, error) {
		ctx, err := authorize(ctx, auth, perms, info.FullMethod)
		if err != nil {
			return nil, err
		}
		return handler(ctx, req)
	}
}

// StreamAuthInterceptor does for streaming calls what UnaryAuthInterceptor
// does for unary ones.
func StreamAuthInterceptor(auth Authenticator, perms Permissions) grpc.StreamServerInterceptor {
	return func(srv any, ss grpc.ServerStream, info *grpc.StreamServerInfo,
		handler grpc.StreamHandler,
	) error {
		ctx, err := authorize(ss.Context(), auth, perms, info.FullMethod)
		if err != nil {
			return err
		}
		return handler(srv, contextStream{ServerStream: ss, ctx: ctx})
	}
}

// authorize returns the context a call of method runs with, or the status
// error that refuses it.
func authorize(ctx context.Context, auth Authenticator, perms Permissions, method string) (context.Context, error) {
	p, ok := perms[method]
	if !ok {
		return nil, errDenied
	}
	if p == role.Public {
		return ctx, nil
	}
	ctx, err := auth.Authenticate(ctx, method)
	if err != nil {
		return nil, errSignIn
	}
	id, ok := role.FromContext(ctx)
	if !ok {
		return nil, errSignIn
	}
	if !role.Allows(id, p) {
		return nil, errDenied
	}
	return ctx, nil
}

// contextStream is a server stream with its context replaced.
type contextStream struct {
	grpc.ServerStream
	ctx context.Context
}

// Context returns the stream's replaced context.
func (s contextStream) Context() context.Context { return s.ctx }
