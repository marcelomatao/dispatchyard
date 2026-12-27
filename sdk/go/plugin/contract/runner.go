package contract

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/durationpb"

	runnerv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/plugin/runner/v1"
	"github.com/marcelomatao/dispatchyard/internal/stepsign"
)

// RunnerWait bounds how long a runner suite waits for one step to start
// or end: long enough for a cluster to pull an image.
const RunnerWait = 3 * time.Minute

// Runner checks the runner protocol's promises against a runner plugin,
// on a machine its grants name whose steps can run sh:
//   - a request with no program is InvalidArgument, a machine the grants
//     do not name NotFound, and a Stop of a lease with no step NotFound;
//   - a step's stream opens with Started, holds its standard output, and
//     ends with Exited and its exit code, and nothing after it;
//   - a lease runs one step at a time: a second is AlreadyExists;
//   - a Stop ends a running step by a signal, and the lease can run a
//     step again once it has;
//   - cancelling the call stops the step: the lease can run again, and
//     has no step to stop.
//
// Its leases are named afresh at each call, so two suites on one machine
// do not meet.
func Runner(t *testing.T, conn grpc.ClientConnInterface, machine string) {
	t.Helper()
	describes(t, conn, "runner")
	c := runnerv1.NewRunnerClient(conn)
	lease := func(n string) string { return "lse_CONTRACT" + n + "_" + rand.Text()[:8] }
	l0, l1, l2, l3 := lease("0"), lease("1"), lease("2"), lease("3")
	refused(t, "a step with no program", firstEvent(t, c, &runnerv1.RunRequest{LeaseId: l0, Machine: machine}),
		codes.InvalidArgument)
	refused(t, "a machine no grant names", firstEvent(t, c, &runnerv1.RunRequest{LeaseId: l0,
		Machine: "no-such-machine-" + machine, Argv: []string{"true"}}), codes.NotFound)
	_, err := c.Stop(ctx(t), &runnerv1.StopRequest{LeaseId: l0})
	refused(t, "a Stop of a lease with no step", err, codes.NotFound)

	got := runStep(t.Context(), c, machine, l1, nil, "sh", "-c", "echo contract-out; exit 7")
	if got.err != nil || !got.startedFirst || got.exited == nil || got.exited.GetCode() != 7 || got.afterExited ||
		!strings.Contains(got.out, "contract-out") || got.otherStream {
		t.Errorf("a step that exits 7: %+v", got)
	}

	// A step that runs until it is stopped.
	done := startLong(t.Context(), t, c, machine, l2)
	refused(t, "a second step under a lease whose step runs",
		firstEvent(t, c, &runnerv1.RunRequest{LeaseId: l2, Machine: machine, Argv: []string{"true"}}),
		codes.AlreadyExists)
	if _, err := c.Stop(ctx(t), &runnerv1.StopRequest{LeaseId: l2, Grace: durationpb.New(time.Second)}); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if got := ended(t, done); got.err != nil || got.exited.GetCode() != -1 || got.exited.GetSignal() == "" {
		t.Errorf("a stopped step: %+v, want it ended by a signal", got)
	}
	if got := runStep(t.Context(), c, machine, l2, nil, "true"); got.err != nil || !got.startedFirst || got.exited.GetCode() != 0 {
		t.Errorf("a step under the lease once its first ended: %+v", got)
	}

	// A step whose call is cancelled.
	cctx, cancel := context.WithCancel(t.Context())
	done = startLong(cctx, t, c, machine, l3)
	cancel()
	ended(t, done)
	deadline := time.Now().Add(RunnerWait)
	for {
		got := runStep(t.Context(), c, machine, l3, nil, "true")
		if got.err == nil && got.exited.GetCode() == 0 {
			break
		}
		if status.Code(got.err) != codes.AlreadyExists || time.Now().After(deadline) {
			t.Fatalf("a step under a lease whose call was cancelled: %+v, want it to run once the first has stopped", got)
		}
		time.Sleep(time.Second)
	}
	_, err = c.Stop(ctx(t), &runnerv1.StopRequest{LeaseId: l3})
	refused(t, "a Stop of a lease whose step's call was cancelled", err, codes.NotFound)
}

// RunnerUnconfigured checks that a runner that has not taken its grants runs
// no step: a Run is FailedPrecondition. plugintest.StartUnconfigured starts
// one.
func RunnerUnconfigured(t *testing.T, conn grpc.ClientConnInterface) {
	t.Helper()
	refused(t, "a step before Configure", firstEvent(t, runnerv1.NewRunnerClient(conn), &runnerv1.RunRequest{
		LeaseId: "lse_UNCONFIGURED", Machine: "builder-1", Argv: []string{"true"}}), codes.FailedPrecondition)
}

// SignedOnly checks that a runner that was granted customer's key runs only
// what that key signed: a step with no signature, one signed with another
// key, for another machine or for another lease, and one whose command is not
// the signed one are each PermissionDenied.
func SignedOnly(t *testing.T, conn grpc.ClientConnInterface, customer, machine string, key ed25519.PrivateKey) {
	t.Helper()
	_, other, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	step := stepsign.Step{Lease: "lse_SIGNED_" + rand.Text()[:8], Machine: machine, Argv: []string{"true"}}
	elsewhere, another, changed := step, step, step
	elsewhere.Machine = "not-" + machine
	another.Lease += "X"
	changed.Argv = []string{"true", "changed"}
	c := runnerv1.NewRunnerClient(conn)
	for _, tt := range []struct {
		what   string
		signed stepsign.Step
		key    ed25519.PrivateKey
	}{
		{"a step with no signature", step, nil},
		{"a step signed with a key that was not granted", step, other},
		{"a step signed for another machine", elsewhere, key},
		{"a step signed for another lease", another, key},
		{"a step with another command than the signed one", changed, key},
	} {
		r := &runnerv1.RunRequest{LeaseId: step.Lease, Customer: customer, Machine: machine, Argv: step.Argv}
		if tt.key != nil {
			r.Signature = signature(stepsign.Sign(tt.key, tt.signed, time.Now()))
		}
		refused(t, tt.what, firstEvent(t, c, r), codes.PermissionDenied)
	}
}

func signature(s stepsign.Signature) *runnerv1.StepSignature {
	return &runnerv1.StepSignature{SignedAtUnixNano: s.At.UnixNano(), Ed25519: s.Sig}
}

// SignedOnce checks that a step that an agent of customer signed with key runs
// once on machine, though two runners are sent it: first and second, each one
// broker's, both granted the key. It returns the signature's mark.
func SignedOnce(t *testing.T, first, second grpc.ClientConnInterface, customer, machine string, key ed25519.PrivateKey) (mark string) {
	t.Helper()
	step := stepsign.Step{Lease: "lse_ONCE_" + rand.Text()[:8], Machine: machine, Argv: []string{"true"}}
	s := stepsign.Sign(key, step, time.Now())
	send := func(conn grpc.ClientConnInterface) error {
		stream, err := runnerv1.NewRunnerClient(conn).Run(ctx(t), &runnerv1.RunRequest{LeaseId: step.Lease, Customer: customer,
			Machine: machine, Argv: step.Argv, Signature: signature(s)})
		for err == nil {
			_, err = stream.Recv()
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		return err
	}
	if err := send(first); err != nil {
		t.Fatalf("a signed step: %v", err)
	}
	refused(t, "a signed step sent to the machine's other runner", send(second), codes.PermissionDenied)
	return s.Mark()
}

// startLong starts a step under lease that runs until it is stopped, and
// waits until it has written that it is ready. Its result comes on done.
// If the suite ends first, the step is stopped and waited for.
func startLong(ctx context.Context, t *testing.T, c runnerv1.RunnerClient, machine, lease string) chan ran {
	t.Helper()
	ready := make(chan struct{})
	done := make(chan ran, 1)
	go func() { done <- runStep(ctx, c, machine, lease, ready, "sh", "-c", "echo contract-ready; sleep 600") }()
	t.Cleanup(func() {
		_, _ = c.Stop(context.WithoutCancel(ctx), &runnerv1.StopRequest{LeaseId: lease, Grace: durationpb.New(time.Second)})
	})
	select {
	case <-ready:
	case got := <-done:
		done <- got
		t.Fatalf("a step that should run until stopped ended: %+v", got)
	case <-time.After(RunnerWait):
		t.Fatal("a step never started")
	}
	return done
}

// ended waits for a step's result.
func ended(t *testing.T, done chan ran) ran {
	t.Helper()
	select {
	case got := <-done:
		return got
	case <-time.After(RunnerWait):
		t.Fatal("a stopped step did not end")
		return ran{}
	}
}

// ran is what one step's stream held.
type ran struct {
	out                       string
	startedFirst, afterExited bool
	// otherStream: output came on a stream that is not standard output.
	otherStream bool
	exited      *runnerv1.Exited
	err         error
}

// runStep runs argv under lease and reads its stream to its end, within
// RunnerWait; ready, if given, is closed once the output holds
// "contract-ready".
func runStep(ctx context.Context, c runnerv1.RunnerClient, machine, lease string, ready chan struct{}, argv ...string) ran {
	ctx, cancel := context.WithTimeout(ctx, RunnerWait)
	defer cancel()
	s, err := c.Run(ctx, &runnerv1.RunRequest{LeaseId: lease, Machine: machine, Argv: argv,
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
		if o := e.GetOutput(); o != nil {
			out.Write(o.GetData())
			r.otherStream = r.otherStream || o.GetStream() != runnerv1.Stream_STREAM_STDOUT && strings.Contains(string(o.GetData()), "contract-out")
		}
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
