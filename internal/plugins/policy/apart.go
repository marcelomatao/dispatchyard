package policy

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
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
	// maxData and maxCPU, in bytes and seconds, are what such a process may
	// use. The system ends it at either.
	maxData, maxCPU = 512 << 20, 3
	// maxCalls is how many run at a time.
	maxCalls = 4
)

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
		if err := syscall.Setrlimit(r, &syscall.Rlimit{Cur: most, Max: most}); err != nil {
			return 1
		}
	}
	b, err := io.ReadAll(in)
	if err != nil {
		return 1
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
		return 1
	}
	if status.Code(err) == codes.InvalidArgument {
		_, _ = io.WriteString(out, status.Convert(err).Message())
		return refusedCode
	}
	if err != nil {
		return 1
	}
	if b, err = proto.Marshal(answer); err != nil {
		return 1
	}
	if _, err = out.Write(b); err != nil {
		return 1
	}
	return 0
}

// apart serves the protocol by a process for each call.
type apart struct {
	policyv1.UnimplementedPolicyServer
	program string
	calls   chan struct{}
}

func newApart(program string) *apart {
	return &apart{program: program, calls: make(chan struct{}, maxCalls)}
}

// errEnded is that a policy used up its time or memory.
var errEnded = errors.New("the policy takes too long or too much memory")

func (a *apart) call(ctx context.Context, method string, in, out proto.Message) error {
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
	ctx, cancel := context.WithTimeout(ctx, wait+100*time.Millisecond) // the process's own time is up first
	defer cancel()
	cmd := exec.CommandContext(ctx, a.program, callArg, method) //nolint:gosec // this program itself
	cmd.Env, cmd.Stdin, cmd.WaitDelay = []string{}, bytes.NewReader(b), 100*time.Millisecond
	var got bytes.Buffer
	// With no Stderr, os/exec opens /dev/null, which a plugin's sandbox forbids.
	cmd.Stdout, cmd.Stderr = &got, io.Discard
	err = cmd.Run()
	var ended *exec.ExitError
	switch {
	case errors.As(err, &ended) && ended.ExitCode() == refusedCode:
		return status.Error(codes.InvalidArgument, got.String())
	case errors.As(err, &ended):
		return errEnded
	case err != nil:
		return status.Error(codes.Internal, "no process for the call")
	}
	if err := proto.Unmarshal(got.Bytes(), out); err != nil {
		return status.Error(codes.Internal, "the call's process gave no answer")
	}
	return nil
}

// Check implements the protocol.
func (a *apart) Check(ctx context.Context, r *policyv1.CheckRequest) (*policyv1.CheckResponse, error) {
	out := &policyv1.CheckResponse{}
	if err := a.call(ctx, "check", r, out); errors.Is(err, errEnded) {
		return &policyv1.CheckResponse{Problem: err.Error()}, nil
	} else if err != nil {
		return nil, err
	}
	return out, nil
}

// Decide implements the protocol.
func (a *apart) Decide(ctx context.Context, r *policyv1.DecideRequest) (*policyv1.DecideResponse, error) {
	out := &policyv1.DecideResponse{}
	if err := a.call(ctx, "decide", r, out); errors.Is(err, errEnded) {
		return &policyv1.DecideResponse{Problem: err.Error()}, nil
	} else if err != nil {
		return nil, err
	}
	return out, nil
}
