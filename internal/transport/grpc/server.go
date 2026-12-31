// Package grpctransport serves Dispatchyard's admin API over gRPC. It is a
// thin adapter: every call is checked against the permission its method
// needs, with an Authenticator naming the caller, and the calls themselves
// hold no domain logic.
package grpctransport

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"runtime"
	"sync/atomic"

	"google.golang.org/grpc"

	adminv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/admin/v1"
	"github.com/marcelomatao/dispatchyard/internal/identity/role"
	"github.com/marcelomatao/dispatchyard/internal/observe"
)

// maxRecvBytes bounds one request. Admin calls are small; 1 MiB is generous.
const maxRecvBytes = 1 << 20

// Options configure a Server.
type Options struct {
	// Version is the running binary's version, as Version reports it.
	Version string
	// Authenticator names the caller of every call that is not public. It
	// is required.
	Authenticator Authenticator
	// Requests records every call, refused ones included. Nil records none.
	Requests *observe.Requests
	// Backend is what the admin calls read and change. Its nil services
	// answer their calls Unavailable.
	Backend Backend
	// Logger receives the causes of calls that failed inside the broker,
	// which callers see only as Internal. Nil discards them.
	Logger *slog.Logger
}

// Server is the admin API's gRPC server.
type Server struct {
	grpc  *grpc.Server
	admin *adminService
}

// New returns a server for the admin API. It does not listen until Serve.
func New(opts Options) (*Server, error) {
	if opts.Authenticator == nil {
		return nil, errors.New("grpc server: no authenticator")
	}
	admin := &adminService{version: opts.Version, backend: opts.Backend, log: opts.Logger}
	srv := grpc.NewServer(
		grpc.MaxRecvMsgSize(maxRecvBytes),
		// Observe runs first, outside sign-in, so refused calls are recorded.
		grpc.ChainUnaryInterceptor(UnaryObserveInterceptor(opts.Requests),
			UnaryAuthInterceptor(opts.Authenticator, adminPermissions())),
		grpc.ChainStreamInterceptor(StreamObserveInterceptor(opts.Requests),
			StreamAuthInterceptor(opts.Authenticator, adminPermissions())),
	)
	adminv1.RegisterAdminServiceServer(srv, admin)
	return &Server{grpc: srv, admin: admin}, nil
}

// Serve answers calls on lis until Shutdown. It returns nil after Shutdown,
// also when Shutdown came first, and it always closes lis.
func (s *Server) Serve(lis net.Listener) error {
	if err := s.grpc.Serve(lis); !errors.Is(err, grpc.ErrServerStopped) {
		return err
	}
	return nil
}

// Shutdown makes Health report NOT_SERVING, stops taking calls and waits for
// running ones to finish, or until ctx is done, when it cuts them off.
func (s *Server) Shutdown(ctx context.Context) {
	s.admin.stopping.Store(true)
	done := make(chan struct{})
	go func() {
		s.grpc.GracefulStop()
		close(done)
	}()
	select {
	case <-done:
	case <-ctx.Done():
		s.grpc.Stop()
		<-done
	}
}

// adminPermissions is the permission each admin API method needs. Every
// method New registers has an entry (TestEveryMethodHasAPermission); one
// without is refused to everyone. Health is public, as the liveness probe
// that says only whether the broker serves; everything else needs a role.
func adminPermissions() Permissions {
	return Permissions{
		adminv1.AdminService_Health_FullMethodName:  role.Public,
		adminv1.AdminService_Version_FullMethodName: role.Read,

		adminv1.AdminService_CreateCustomer_FullMethodName:   role.Manage,
		adminv1.AdminService_ListCustomers_FullMethodName:    role.Read,
		adminv1.AdminService_ListAgents_FullMethodName:       role.Read,
		adminv1.AdminService_ListSessions_FullMethodName:     role.Read,
		adminv1.AdminService_ListBlockers_FullMethodName:     role.Read,
		adminv1.AdminService_GetBlocker_FullMethodName:       role.Read,
		adminv1.AdminService_AnswerBlocker_FullMethodName:    role.Answer,
		adminv1.AdminService_OverruleAnswer_FullMethodName:   role.Answer,
		adminv1.AdminService_ListAnswers_FullMethodName:      role.Read,
		adminv1.AdminService_CreateDelegation_FullMethodName: role.Manage,
		adminv1.AdminService_ListDelegations_FullMethodName:  role.Manage,
		adminv1.AdminService_RevokeDelegation_FullMethodName: role.Manage,

		// Admins and operators propose, reject and remove rules, which no one
		// permission is: the service refuses the others.
		adminv1.AdminService_ListRules_FullMethodName:            role.Read,
		adminv1.AdminService_ProposeRules_FullMethodName:         role.Read,
		adminv1.AdminService_ConfirmRule_FullMethodName:          role.Answer,
		adminv1.AdminService_RejectRule_FullMethodName:           role.Read,
		adminv1.AdminService_RollBackRule_FullMethodName:         role.Answer,
		adminv1.AdminService_RemoveRule_FullMethodName:           role.Read,
		adminv1.AdminService_ListLearnedValues_FullMethodName:    role.Read,
		adminv1.AdminService_RollBackLearnedValue_FullMethodName: role.Manage,
	}
}

// adminService implements AdminService.
type adminService struct {
	adminv1.UnimplementedAdminServiceServer

	version  string
	backend  Backend
	log      *slog.Logger // nil discards
	stopping atomic.Bool
}

// Health reports SERVING until shutdown starts, then NOT_SERVING.
func (a *adminService) Health(context.Context, *adminv1.HealthRequest) (*adminv1.HealthResponse, error) {
	status := adminv1.HealthResponse_STATUS_SERVING
	if a.stopping.Load() {
		status = adminv1.HealthResponse_STATUS_NOT_SERVING
	}
	return &adminv1.HealthResponse{Status: status}, nil
}

// Version reports the binary's version and the Go version it was built with.
func (a *adminService) Version(context.Context, *adminv1.VersionRequest) (*adminv1.VersionResponse, error) {
	return &adminv1.VersionResponse{Version: a.version, GoVersion: runtime.Version()}, nil
}
