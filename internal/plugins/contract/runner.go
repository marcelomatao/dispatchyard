package contract

import (
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/protobuf/types/known/durationpb"

	runnerv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/plugin/runner/v1"
)

// RunnerWait bounds how long a runner suite waits for one step to start
// or end: long enough for a cluster to pull an image.
const RunnerWait = 3 * time.Minute

// Runner checks the runner protocol's promises against a runner plugin,
// on a machine its grants name whose steps can run sh:
//   - a request with no program is InvalidArgument, a machine the grants
//     do not name NotFound, and a Stop of a lease with no step NotFound;
//   - a step's stream opens with Started, holds its output, and ends with
//     Exited and its exit code, and nothing after it;
//   - a lease runs one step at a time: a second is AlreadyExists;
//   - a Stop ends a running step by a signal, and the lease can run a
//     step again once it has.
func Runner(t *testing.T, conn grpc.ClientConnInterface, machine string) {
	t.Helper()
	describes(t, conn, "runner")
	c := runnerv1.NewRunnerClient(conn)
	refused(t, "a step with no program", firstEvent(t, c, &runnerv1.RunRequest{LeaseId: "lse_CONTRACT0", Machine: machine}),
		codes.InvalidArgument)
	refused(t, "a machine no grant names", firstEvent(t, c, &runnerv1.RunRequest{LeaseId: "lse_CONTRACT0",
		Machine: "no-such-machine-" + machine, Argv: []string{"true"}}), codes.NotFound)
	_, err := c.Stop(ctx(t), &runnerv1.StopRequest{LeaseId: "lse_CONTRACT0"})
	refused(t, "a Stop of a lease with no step", err, codes.NotFound)

	got := runStep(t, c, machine, "lse_CONTRACT1", nil, "sh", "-c", "echo contract-out; exit 7")
	if got.err != nil || !got.startedFirst || got.exited == nil || got.exited.GetCode() != 7 || got.afterExited ||
		!strings.Contains(got.out, "contract-out") {
		t.Errorf("a step that exits 7: %+v", got)
	}

	ready := make(chan struct{})
	done := make(chan ran, 1)
	go func() {
		done <- runStep(t, c, machine, "lse_CONTRACT2", ready, "sh", "-c", "echo contract-ready; sleep 600")
	}()
	select {
	case <-ready:
	case <-time.After(RunnerWait):
		t.Fatal("a step never started")
	}
	refused(t, "a second step under a lease whose step runs",
		firstEvent(t, c, &runnerv1.RunRequest{LeaseId: "lse_CONTRACT2", Machine: machine, Argv: []string{"true"}}),
		codes.AlreadyExists)
	if _, err := c.Stop(ctx(t), &runnerv1.StopRequest{LeaseId: "lse_CONTRACT2", Grace: durationpb.New(time.Second)}); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	select {
	case got := <-done:
		if got.err != nil || got.exited.GetCode() != -1 || got.exited.GetSignal() == "" {
			t.Errorf("a stopped step: %+v, want it ended by a signal", got)
		}
	case <-time.After(RunnerWait):
		t.Fatal("a stopped step did not end")
	}
	if got := runStep(t, c, machine, "lse_CONTRACT2", nil, "true"); got.err != nil || got.exited.GetCode() != 0 {
		t.Errorf("a step under the lease once its first ended: %+v", got)
	}
}

// ran is what one step's stream held.
type ran struct {
	out                       string
	startedFirst, afterExited bool
	exited                    *runnerv1.Exited
	err                       error
}

// runStep runs argv under lease and reads its stream to its end; ready,
// if given, is closed once the output holds "contract-ready".
func runStep(t *testing.T, c runnerv1.RunnerClient, machine, lease string, ready chan struct{}, argv ...string) ran {
	s, err := c.Run(ctx(t), &runnerv1.RunRequest{LeaseId: lease, Machine: machine, Argv: argv,
		Caps: &runnerv1.Caps{MemoryHighBytes: 64 << 20, CpuMillis: 250}})
	if err != nil {
		return ran{err: err}
	}
	var r ran
	var out strings.Builder
	for i := 0; ; i++ {
		e, err := s.Recv()
		if errors.Is(err, io.EOF) {
			r.out = out.String()
			return r
		}
		if err != nil {
			r.out, r.err = out.String(), err
			return r
		}
		if r.exited != nil {
			r.afterExited = true
		}
		r.startedFirst = r.startedFirst || i == 0 && e.GetStarted() != nil
		out.Write(e.GetOutput().GetData())
		if ready != nil && strings.Contains(out.String(), "contract-ready") {
			close(ready)
			ready = nil
		}
		if e.GetExited() != nil {
			r.exited = e.GetExited()
		}
	}
}

// firstEvent is the error a Run gives, at its call or its first event.
func firstEvent(t *testing.T, c runnerv1.RunnerClient, r *runnerv1.RunRequest) error {
	s, err := c.Run(ctx(t), r)
	if err == nil {
		_, err = s.Recv()
	}
	return err
}
