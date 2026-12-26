// Package runner holds what every runner plugin shares: the checks on a
// step it is asked to run, the steps it runs now by lease, and serving it
// on the broker's socket. Each runner is its own program, so the
// libraries one runner needs are never compiled into the broker.
package runner

import (
	"context"
	"fmt"
	"net"
	"os"
	"strings"
	"sync"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/status"

	runnerv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/plugin/runner/v1"
	pluginv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/plugin/v1"
	"github.com/marcelomatao/dispatchyard/internal/plugins"
	"github.com/marcelomatao/dispatchyard/internal/stepsign"
)

// DefaultGrace is how long a step has to end once asked to stop.
const DefaultGrace = 10 * time.Second

// maxLeaseID bounds a lease id, which names a unit or a job.
const maxLeaseID = 40

// Check refuses, as InvalidArgument, a request that names no lease or
// machine, a lease id that is not letters, digits and underscores, or no
// program.
func Check(r *runnerv1.RunRequest) error {
	if err := CheckLease(r.GetLeaseId()); err != nil {
		return err
	}
	if r.GetMachine() == "" {
		return status.Error(codes.InvalidArgument, "runner: the request names no machine")
	}
	if len(r.GetArgv()) == 0 || r.GetArgv()[0] == "" {
		return status.Error(codes.InvalidArgument, "runner: the request names no program")
	}
	if strings.HasPrefix(r.GetArgv()[0], "-") {
		return status.Error(codes.InvalidArgument, "runner: the program's name starts with -")
	}
	size := 0
	for _, a := range r.GetArgv() {
		size += len(a) + 1
		if strings.IndexByte(a, 0) >= 0 {
			return status.Error(codes.InvalidArgument, "runner: a word of the command holds a NUL")
		}
	}
	if size > MaxArgv {
		return status.Errorf(codes.InvalidArgument, "runner: the command is over %d bytes", MaxArgv)
	}
	return nil
}

// Signed refuses, as PermissionDenied, a request whose step is not signed
// as the runner's step_keys, read into c, need. A signature counts once, so
// ask only when the step is about to run. It returns the signature's mark,
// which the runner keeps where every runner of the machine looks, and refuses
// the step with ErrUsed when it is there already; the mark is empty when
// steps need no signature.
func Signed(c *stepsign.Checker, r *runnerv1.RunRequest) (mark string, err error) {
	var s stepsign.Signature
	if sig := r.GetSignature(); sig != nil {
		s = stepsign.Signature{At: time.Unix(0, sig.GetSignedAtUnixNano()), Sig: sig.GetEd25519()}
	}
	step := stepsign.Step{Lease: r.GetLeaseId(), Machine: r.GetMachine(), Argv: r.GetArgv()}
	if err := c.Check(r.GetCustomer(), step, s); err != nil {
		return "", status.Error(codes.PermissionDenied, err.Error())
	}
	if !c.Needed() {
		return "", nil
	}
	return s.Mark(), nil
}

// ErrUsed refuses a step whose signature another runner of its machine used.
var ErrUsed = status.Error(codes.PermissionDenied, "runner: the step's signature was used already, through another broker")

// CheckLease refuses, as InvalidArgument, an id that could not name one
// unit or job.
func CheckLease(id string) error {
	ok := id != "" && len(id) <= maxLeaseID
	for _, c := range id {
		ok = ok && (c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_')
	}
	if !ok {
		return status.Errorf(codes.InvalidArgument, "runner: lease id %q is not one", id)
	}
	return nil
}

// MaxArgv bounds a step's command line, its words and a byte each.
const MaxArgv = 64 << 10

// Grace is r's grace, or DefaultGrace when it gives none.
func Grace(r *runnerv1.StopRequest) time.Duration {
	if d := r.GetGrace().AsDuration(); d > 0 {
		return d
	}
	return DefaultGrace
}

// Steps are the steps a runner runs now, by lease.
type Steps struct {
	// MinGrace is the least time a stopped step has to end, whatever the
	// broker asks; zero means DefaultGrace.
	MinGrace time.Duration

	mu      sync.Mutex
	running map[string]func(grace time.Duration)
}

// Begin records that lease's step runs, and stop stops it. It refuses,
// as AlreadyExists, a lease whose step still runs. Call done when the
// step has ended.
func (s *Steps) Begin(lease string, stop func(grace time.Duration)) (done func(), err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.running[lease]; ok {
		return nil, status.Errorf(codes.AlreadyExists, "runner: lease %s already runs a step", lease)
	}
	if s.running == nil {
		s.running = map[string]func(time.Duration){}
	}
	s.running[lease] = stop
	return func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		delete(s.running, lease)
	}, nil
}

// Stop stops lease's step, giving it grace to end, and at least MinGrace,
// so that it can save its work, and writes that it was
// asked to on standard error, which is the runner's own log. It refuses, as
// NotFound, a lease with no running step.
func (s *Steps) Stop(lease string, grace time.Duration) error {
	s.mu.Lock()
	stop, ok := s.running[lease]
	s.mu.Unlock()
	if !ok {
		return status.Errorf(codes.NotFound, "runner: lease %s runs no step", lease)
	}
	least := s.MinGrace
	if least == 0 {
		least = DefaultGrace
	}
	grace = max(grace, least)
	fmt.Fprintf(os.Stderr, "runner: the broker asked to stop lease %s's step; it has %v to end\n", lease, grace)
	stop(grace)
	return nil
}

// Server is what a runner plugin serves.
type Server interface {
	pluginv1.PluginServer
	runnerv1.RunnerServer
}

// Serve serves r on the unix socket at path until ctx ends, then stops
// once the calls under way are done.
func Serve(ctx context.Context, path string, r Server) error {
	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "unix", path)
	if err != nil {
		return fmt.Errorf("runner: %w", err)
	}
	s := grpc.NewServer(plugins.ServerOptions()...)
	healthpb.RegisterHealthServer(s, health.NewServer())
	pluginv1.RegisterPluginServer(s, r)
	runnerv1.RegisterRunnerServer(s, r)
	stop := context.AfterFunc(ctx, s.GracefulStop)
	defer stop()
	return s.Serve(ln)
}
