package policy

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"sync"
	"syscall"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	policyv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/plugin/policy/v1"
	"github.com/marcelomatao/dispatchyard/sdk/go/plugin"
)

const (
	// callArg is the first argument of a process that takes one call.
	callArg = "one-call"
	// refusedCode is how such a process ends when the call's answer is
	// InvalidArgument, whose message is then its output.
	refusedCode = 3
	// brokenCode is how it ends when it could not take the call. A signal
	// has no code, and Go ends a process that is out of memory or processor
	// time with a code above it.
	brokenCode = 1
	// maxCPU, in seconds, is what such a process may use of the processor.
	maxCPU = 3
	// maxCalls is how many run at a time.
	maxCalls = 2
	// rest is how long a policy that did not end is not run again, so that
	// it does not keep the others from running.
	rest = time.Minute
)

// maxData, in bytes, is what such a process may use of memory. The processes
// of maxCalls calls and the plugin's own fit in the 256 MiB that the Helm
// chart gives a plugin.
var maxData uint64 = 160 << 20

// MainApart is plugin.Main of Plugin for a language whose policies cannot be
// trusted to end, or to stay small. Each call runs in a process of its own,
// which is killed when its time is up.
func MainApart(manifest []byte, l Language) {
	if len(os.Args) == 3 && os.Args[1] == callArg {
		os.Exit(oneCall(os.Args[2], &server{language: l}, os.Stdin, os.Stdout))
	}
	program, err := os.Executable()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	p := Plugin(manifest, l)
	p.Register = func(r grpc.ServiceRegistrar) { policyv1.RegisterPolicyServer(r, newApart(program)) }
	plugin.Main(p)
}

// oneCall answers the call of method that in holds on out, and returns the
// process's exit code.
func oneCall(method string, s *server, in io.Reader, out io.Writer) int {
	for r, most := range map[int]uint64{syscall.RLIMIT_DATA: maxData, syscall.RLIMIT_CPU: maxCPU} {
		// Past the first number the process gets SIGXCPU, past the second
		// SIGKILL, which would look like someone else's.
		if err := syscall.Setrlimit(r, &syscall.Rlimit{Cur: most, Max: most + 1}); err != nil {
			return brokenCode
		}
	}
	b, err := io.ReadAll(in)
	if err != nil {
		return brokenCode
	}
	var answer proto.Message
	switch method {
	case "check":
		r := &policyv1.CheckRequest{}
		if err = proto.Unmarshal(b, r); err == nil {
			answer, err = s.Check(context.Background(), r)
		}
	case "decide":
		r := &policyv1.DecideRequest{}
		if err = proto.Unmarshal(b, r); err == nil {
			answer, err = s.Decide(context.Background(), r)
		}
	default:
		return brokenCode
	}
	if status.Code(err) == codes.InvalidArgument {
		_, _ = io.WriteString(out, status.Convert(err).Message())
		return refusedCode
	}
	if err != nil {
		return brokenCode
	}
	if b, err = proto.Marshal(answer); err != nil {
		return brokenCode
	}
	if _, err = out.Write(b); err != nil {
		return brokenCode
	}
	return 0
}

// apart serves the protocol by a process for each call.
type apart struct {
	policyv1.UnimplementedPolicyServer
	program string
	calls   chan struct{}

	mu sync.Mutex
	// endless are the policies that did not end, by their hash, and until
	// when they rest.
	endless map[[sha256.Size]byte]time.Time
}

func newApart(program string) *apart {
	return &apart{program: program, calls: make(chan struct{}, maxCalls), endless: map[[sha256.Size]byte]time.Time{}}
}

// errEnded is that a policy used up its time or memory.
var errEnded = errors.New("the policy takes too long or too much memory")

// call answers the call of method about policy that in holds in out.
func (a *apart) call(ctx context.Context, method, policy string, in, out proto.Message) error {
	id := sha256.Sum256([]byte(policy))
	if a.rests(id) {
		return errEnded
	}
	b, err := proto.Marshal(in)
	if err != nil {
		return status.Error(codes.Internal, "the call cannot be passed on")
	}
	select {
	case a.calls <- struct{}{}:
		defer func() { <-a.calls }()
	case <-ctx.Done():
		return status.FromContextError(ctx.Err()).Err()
	}
	answer, err := a.run(ctx, method, b)
	if errors.Is(err, errEnded) {
		a.mu.Lock()
		a.endless[id] = time.Now().Add(rest)
		a.mu.Unlock()
	}
	if err != nil {
		return err
	}
	if err := proto.Unmarshal(answer, out); err != nil {
		return status.Error(codes.Internal, "the call's process gave no answer")
	}
	return nil
}

// rests reports whether the policy id did not end lately.
func (a *apart) rests(id [sha256.Size]byte) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	now := time.Now()
	maps.DeleteFunc(a.endless, func(_ [sha256.Size]byte, until time.Time) bool { return !now.Before(until) })
	_, ok := a.endless[id]
	return ok
}

// run gives in to a new process and returns what it answers. Its error is
// errEnded only when the policy used up what it may, and never when something
// else ended the process.
func (a *apart) run(ctx context.Context, method string, in []byte) ([]byte, error) {
	own, cancel := context.WithTimeout(ctx, wait+100*time.Millisecond) // the process's own time is up first
	defer cancel()
	cmd := exec.CommandContext(own, a.program, callArg, method) //nolint:gosec // this program itself
	cmd.Env, cmd.Stdin, cmd.WaitDelay = []string{}, bytes.NewReader(in), 100*time.Millisecond
	var got bytes.Buffer
	// With no Stderr, os/exec opens /dev/null, which a plugin's sandbox forbids.
	cmd.Stdout, cmd.Stderr = &got, io.Discard
	err := cmd.Run()
	var ended *exec.ExitError
	switch {
	case err == nil:
		return got.Bytes(), nil
	case ctx.Err() != nil: // the caller's time was up, before the policy's was
		return nil, status.FromContextError(ctx.Err()).Err()
	case own.Err() != nil:
		return nil, errEnded
	case !errors.As(err, &ended):
		return nil, status.Error(codes.Internal, "no process for the call")
	case ended.ExitCode() == refusedCode:
		return nil, status.Error(codes.InvalidArgument, got.String())
	case ended.ExitCode() > brokenCode:
		return nil, errEnded
	}
	return nil, status.Error(codes.Unavailable, "the call's process was ended")
}

// Check implements the protocol.
func (a *apart) Check(ctx context.Context, r *policyv1.CheckRequest) (*policyv1.CheckResponse, error) {
	out := &policyv1.CheckResponse{}
	if err := a.call(ctx, "check", r.GetPolicy(), r, out); errors.Is(err, errEnded) {
		return &policyv1.CheckResponse{Problem: err.Error()}, nil
	} else if err != nil {
		return nil, err
	}
	return out, nil
}

// Decide implements the protocol.
func (a *apart) Decide(ctx context.Context, r *policyv1.DecideRequest) (*policyv1.DecideResponse, error) {
	out := &policyv1.DecideResponse{}
	if err := a.call(ctx, "decide", r.GetPolicy(), r, out); errors.Is(err, errEnded) {
		return &policyv1.DecideResponse{Problem: err.Error()}, nil
	} else if err != nil {
		return nil, err
	}
	return out, nil
}
