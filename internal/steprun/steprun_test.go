package steprun

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"

	runnerv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/plugin/runner/v1"
	pluginv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/plugin/v1"
	"github.com/marcelomatao/dispatchyard/internal/agentsession"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/lease"
	"github.com/marcelomatao/dispatchyard/internal/plugins/runner"
	"github.com/marcelomatao/dispatchyard/internal/stepsign"
	"github.com/marcelomatao/dispatchyard/internal/store/memory"
)

const acme = eventlog.CustomerID("acme")

// testPod is the pod the fake runner says each step runs in.
const testPod = "3f6c1a2b-9d4e-4f5a-8b7c-0d1e2f3a4b5c"

// fakeRunner runs a step as its mode says: "" streams a start, output
// and an end with a peak; "hold" waits to be stopped or cancelled; "deaf"
// waits to be cancelled, and its Stop finds no step; "eof" ends after its
// start with no end; "fail" refuses the step. Each Run is sent on began,
// and each run that ended by its call's cancelling, on cancelled.
type fakeRunner struct {
	pluginv1.UnimplementedPluginServer
	runnerv1.UnimplementedRunnerServer
	mu        sync.Mutex
	got       *runnerv1.RunRequest
	mode      string
	began     chan string
	stopped   chan string
	cancelled chan string
}

func (f *fakeRunner) Run(r *runnerv1.RunRequest, s grpc.ServerStreamingServer[runnerv1.RunEvent]) error {
	f.mu.Lock()
	f.got = r
	mode := f.mode
	f.mu.Unlock()
	f.began <- r.GetLeaseId()
	if mode == "fail" {
		return status.Error(codes.Unavailable, "ssh: dial 192.0.2.5:22: refused")
	}
	pod := testPod
	if mode == "bad pod" {
		pod = "not-a-pod"
	}
	if err := s.Send(&runnerv1.RunEvent{Event: &runnerv1.RunEvent_Started{Started: &runnerv1.Started{Unit: "u", PodUid: pod, Node: "pool-7", MemoryLimited: mode != "no limit"}}}); err != nil {
		// A run cancelled before the step started is cancelled all the
		// same: say so, as a held step would.
		if s.Context().Err() != nil && (mode == "hold" || mode == "deaf" || mode == "bad pod" || mode == "no limit") {
			f.cancelled <- r.GetLeaseId()
		}
		return err
	}
	switch mode {
	case "eof":
		return nil
	case "hold", "deaf", "bad pod", "no limit":
		select {
		case <-f.stopped:
			return s.Send(&runnerv1.RunEvent{Event: &runnerv1.RunEvent_Exited{Exited: &runnerv1.Exited{Code: -1, Signal: "TERM"}}})
		case <-s.Context().Done():
			f.cancelled <- r.GetLeaseId()
			return s.Context().Err()
		}
	}
	_ = s.Send(&runnerv1.RunEvent{Event: &runnerv1.RunEvent_Output{Output: &runnerv1.Output{Data: []byte("hi")}}})
	return s.Send(&runnerv1.RunEvent{Event: &runnerv1.RunEvent_Exited{Exited: &runnerv1.Exited{Code: 3, PeakMemoryBytes: 4096}}})
}

func (f *fakeRunner) Stop(_ context.Context, r *runnerv1.StopRequest) (*runnerv1.StopResponse, error) {
	f.mu.Lock()
	deaf := f.mode == "deaf"
	f.mu.Unlock()
	if deaf {
		return nil, status.Error(codes.NotFound, "no step")
	}
	f.stopped <- r.GetLeaseId()
	return &runnerv1.StopResponse{}, nil
}

type world struct {
	store  *memory.Store
	leases *lease.Service
	runner *fakeRunner
	svc    *Service
}

func newWorld(t *testing.T) *world {
	t.Helper()
	dir, err := os.MkdirTemp("", "dys")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	f := &fakeRunner{began: make(chan string, 8), stopped: make(chan string, 1), cancelled: make(chan string, 1)}
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() { served <- runner.Serve(ctx, filepath.Join(dir, "s"), f) }()
	t.Cleanup(func() { cancel(); <-served })
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		// Its file is there a moment before it answers.
		if c, err := (&net.Dialer{}).DialContext(t.Context(), "unix", filepath.Join(dir, "s")); err == nil {
			_ = c.Close()
			break
		} else if time.Now().After(deadline) {
			t.Fatal(err)
		}
	}
	conn, err := grpc.NewClient("unix://"+filepath.Join(dir, "s"), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	store := memory.New()
	return &world{store: store, leases: lease.NewService(store, lease.Options{}), runner: f,
		svc: New(store, Options{WatchEvery: 20 * time.Millisecond,
			Runners: map[Machine]Runner{{Customer: acme, Name: "builder-1"}: {Name: "ssh", Client: runnerv1.NewRunnerClient(conn)}}})}
}

func (w *world) holder(t *testing.T, agent string) lease.Holder {
	t.Helper()
	return w.holderOf(t, acme, agent)
}

func (w *world) holderOf(t *testing.T, c eventlog.CustomerID, agent string) lease.Holder {
	t.Helper()
	s, err := agentsession.New(w.store, agentsession.Options{}).Register(t.Context(),
		agentsession.Agent{Customer: c, Name: agent, Owner: "ops"}, "")
	if err != nil {
		t.Fatal(err)
	}
	return lease.Holder{Customer: c, SessionID: s.ID, Agent: agent, Owner: "ops"}
}

func (w *world) granted(t *testing.T, h lease.Holder, machine string) string {
	t.Helper()
	l, err := w.leases.Request(t.Context(), h, lease.Step{Kind: "test", Repo: "r", Command: "c"}, lease.Amounts{MemoryBytes: 1 << 30})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.leases.Grant(t.Context(), h.Customer, l.ID, machine, ""); err != nil && !errors.Is(err, lease.ErrMove) {
		t.Fatal(err)
	}
	return l.ID
}

func (w *world) lease(t *testing.T, id string) lease.Lease {
	t.Helper()
	var l lease.Lease
	if err := w.leases.Read(t.Context(), acme, func(v *lease.View) { l, _ = v.Lease(id) }); err != nil {
		t.Fatal(err)
	}
	return l
}

// A step sent to the broker runs through its machine's runner under the
// lease's cap; the lease starts, every event is passed on, and the
// runner's peak is recorded.
func TestRunRunsTheStepThroughItsMachinesRunner(t *testing.T) {
	w := newWorld(t)
	h := w.holder(t, "build-bot")
	id := w.granted(t, h, "builder-1")
	var events []*runnerv1.RunEvent
	signed := Step{Argv: []string{"make"}, Machine: "builder-1", Signature: stepsign.Signature{At: time.Unix(5, 7), Sig: []byte("sig")}}
	if err := w.svc.Run(t.Context(), h, id, signed, func(e *runnerv1.RunEvent) error {
		events = append(events, e)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(events) != 3 || events[2].GetExited().GetCode() != 3 {
		t.Errorf("events %v", events)
	}
	if g := w.runner.got; g.GetMachine() != "builder-1" || g.GetCustomer() == "" || g.GetArgv()[0] != "make" || g.GetCaps().GetMemoryHighBytes() < 1<<30 {
		t.Errorf("the runner was asked %v", g)
	} else if s := g.GetSignature(); s.GetSignedAtUnixNano() != 5_000_000_007 || string(s.GetEd25519()) != "sig" {
		t.Errorf("the runner got the signature %v", s)
	}
	if l := w.lease(t, id); l.State != lease.Running || l.Peak == nil || *l.Peak != 4096 || l.PeakWithoutCaches || l.Pod != testPod || l.Node != "pool-7" || l.Outcome != lease.Failed {
		t.Errorf("the lease: %s, peak %v, pod %q on %q, outcome %q", l.State, l.Peak, l.Pod, l.Node, l.Outcome)
	}
}

// What the runner saw stands, whatever the agent said while the step ran. An
// outcome that is refused is logged, and the step's end is passed on.
func TestRunRecordsHowTheStepWent(t *testing.T) {
	for name, tc := range map[string]struct {
		first  func(w *world, h lease.Holder, id string) error
		want   string
		logged bool
	}{
		"after the agent's": {first: func(w *world, h lease.Holder, id string) error {
			_, err := w.leases.Outcome(t.Context(), h, id, lease.Succeeded)
			return err
		}, want: lease.Failed},
		"after a runner's": {first: func(w *world, _ lease.Holder, id string) error {
			return w.leases.OutcomeOn(t.Context(), acme, "other", "builder-1", id, lease.Succeeded)
		}, want: lease.Succeeded, logged: true},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			var log bytes.Buffer
			w.svc.log = slog.New(slog.NewTextHandler(&log, nil))
			h := w.holder(t, "build-bot")
			id := w.granted(t, h, "builder-1")
			var last *runnerv1.RunEvent
			if err := w.svc.Run(t.Context(), h, id, Step{Argv: []string{"make"}}, func(e *runnerv1.RunEvent) error {
				last = e
				if e.GetStarted() != nil {
					return tc.first(w, h, id)
				}
				return nil
			}); err != nil || last.GetExited() == nil {
				t.Fatalf("Run = %v, last %v", err, last)
			}
			if got := w.lease(t, id).Outcome; got != tc.want {
				t.Errorf("the outcome is %s, want %s", got, tc.want)
			}
			if strings.Contains(log.String(), "record how a step went") != tc.logged {
				t.Errorf("the log says %q", &log)
			}
		})
	}
}

// Another agent's lease, and one whose machine has no runner, are
// refused, and the lease stays granted.
func TestRunRefusesWhatItCannotRun(t *testing.T) {
	w := newWorld(t)
	h := w.holder(t, "build-bot")
	id := w.granted(t, h, "builder-1")
	none := func(*runnerv1.RunEvent) error { return nil }
	if err := w.svc.Run(t.Context(), w.holder(t, "docs-bot"), id, Step{Argv: []string{"make"}}, none); !errors.Is(err, lease.ErrNoLease) {
		t.Errorf("another agent's lease: %v, want ErrNoLease", err)
	}
	// Another customer's builder-1 is another machine, with no runner.
	globex := w.holderOf(t, "globex", "build-bot")
	if err := w.svc.Run(t.Context(), globex, w.granted(t, globex, "builder-1"), Step{Argv: []string{"make"}}, none); !errors.Is(err, ErrNoRunner) {
		t.Errorf("another customer's machine of the same name: %v, want ErrNoRunner", err)
	}
	elsewhere := Step{Argv: []string{"make"}, Machine: "builder-2", Signature: stepsign.Signature{At: time.Unix(5, 7), Sig: []byte("sig")}}
	if m, ok := errors.AsType[*OtherMachineError](w.svc.Run(t.Context(), h, id, elsewhere, none)); !ok || m.Machine != "builder-1" {
		t.Errorf("a step signed for another machine: %v, want an OtherMachineError naming builder-1", m)
	}
	other := w.granted(t, h, "builder-9")
	if err := w.svc.Run(t.Context(), h, other, Step{Argv: []string{"make"}}, none); !errors.Is(err, ErrNoRunner) {
		t.Errorf("a machine with no runner: %v, want ErrNoRunner", err)
	}
	for _, l := range []string{id, other} {
		if s := w.lease(t, l).State; s != lease.Granted {
			t.Errorf("lease %s is %s, want still granted", l, s)
		}
	}
}

// A step whose lease is released while it runs is stopped; one the
// runner cannot stop, as when it has not begun it, has its run
// cancelled, which stops it too.
func TestRunStopsTheStepOfAReleasedLease(t *testing.T) {
	for _, mode := range []string{"hold", "deaf"} {
		t.Run(mode, func(t *testing.T) {
			w := newWorld(t)
			w.runner.mode = mode
			h := w.holder(t, "build-bot")
			id := w.granted(t, h, "builder-1")
			done := make(chan error, 1)
			go func() {
				done <- w.svc.Run(t.Context(), h, id, Step{Argv: []string{"make"}}, func(*runnerv1.RunEvent) error { return nil })
			}()
			<-w.runner.began
			if _, err := w.leases.Release(t.Context(), h, id, lease.Amounts{}, lease.Change{}); err != nil {
				t.Fatal(err)
			}
			want := map[string]chan string{"hold": w.runner.stopped, "deaf": w.runner.cancelled}[mode]
			select {
			case <-done:
				if mode == "hold" {
					break
				}
				select {
				case <-want:
				case <-time.After(5 * time.Second):
					t.Fatal("the run of a step the runner could not stop was not cancelled")
				}
			case <-time.After(5 * time.Second):
				t.Fatal("the step of a released lease was not stopped")
			}
		})
	}
}

// A step whose lease is no longer known, released long ago, is stopped as
// that of a released one is.
func TestTheStepOfAForgottenLeaseIsStopped(t *testing.T) {
	w := newWorld(t)
	ctx, cancel := context.WithCancel(t.Context())
	watched := make(chan struct{})
	go func() {
		defer close(watched)
		w.svc.watch(ctx, cancel, acme, w.svc.runners[Machine{Customer: acme, Name: "builder-1"}], "lse_FORGOTTEN")
	}()
	defer func() { cancel(); <-watched }()
	select {
	case id := <-w.runner.stopped:
		if id != "lse_FORGOTTEN" {
			t.Errorf("stopped %s", id)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the step was not stopped")
	}
}

// Cancelling a run, as when exec is interrupted, cancels the runner's.
func TestCancellingARunCancelsTheRunners(t *testing.T) {
	w := newWorld(t)
	w.runner.mode = "hold"
	h := w.holder(t, "build-bot")
	id := w.granted(t, h, "builder-1")
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		done <- w.svc.Run(ctx, h, id, Step{Argv: []string{"make"}}, func(*runnerv1.RunEvent) error { return nil })
	}()
	<-w.runner.began
	cancel()
	select {
	case <-w.runner.cancelled:
	case <-time.After(5 * time.Second):
		t.Fatal("the runner's run was not cancelled")
	}
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Errorf("Run = %v, want context.Canceled", err)
	}
}

// A runner that refuses a step, or ends its stream with no end, is
// ErrRunner, naming nothing of what it said; the lease, started, stays
// running for its agent to release.
func TestRunSaysWhenTheRunnerDidNotFinish(t *testing.T) {
	for _, mode := range []string{"fail", "eof"} {
		t.Run(mode, func(t *testing.T) {
			w := newWorld(t)
			w.runner.mode = mode
			h := w.holder(t, "build-bot")
			id := w.granted(t, h, "builder-1")
			// A run left going would wait for the step: a deadline ends it.
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			err := w.svc.Run(ctx, h, id, Step{Argv: []string{"make"}}, func(*runnerv1.RunEvent) error { return nil })
			if !errors.Is(err, ErrRunner) {
				t.Errorf("Run = %v, want ErrRunner", err)
			}
			if s := w.lease(t, id).State; s != lease.Running {
				t.Errorf("the lease is %s, want running", s)
			}
		})
	}
}

// A lease not yet granted is not started, whatever machine it may get.
func TestRunRefusesALeaseNotGranted(t *testing.T) {
	w := newWorld(t)
	h := w.holder(t, "build-bot")
	l, err := w.leases.Request(t.Context(), h, lease.Step{Kind: "test", Repo: "r", Command: "c"}, lease.Amounts{MemoryBytes: 1 << 30})
	if err != nil {
		t.Fatal(err)
	}
	if err := w.svc.Run(t.Context(), h, l.ID, Step{Argv: []string{"make"}}, func(*runnerv1.RunEvent) error { return nil }); !errors.Is(err, lease.ErrMove) {
		t.Errorf("Run of a lease not granted = %v, want ErrMove", err)
	}
	select {
	case id := <-w.runner.began:
		t.Errorf("the runner ran %s", id)
	default:
	}
}

// A step whose pod cannot be recorded, so that no node agent would hold
// it at its memory, is stopped: its run is cancelled and Run says why.
func TestRunStopsAStepWhosePodCannotBeHeld(t *testing.T) {
	for _, mode := range []string{"bad pod", "no limit"} {
		t.Run(mode, func(t *testing.T) {
			w := newWorld(t)
			w.runner.mode = mode
			h := w.holder(t, "build-bot")
			id := w.granted(t, h, "builder-1")
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			err := w.svc.Run(ctx, h, id, Step{Argv: []string{"make"}}, func(*runnerv1.RunEvent) error { return nil })
			if !errors.Is(err, ErrRunner) || !strings.Contains(err.Error(), "could not be recorded") {
				t.Fatalf("Run = %v, want ErrRunner saying the pod could not be recorded", err)
			}
			select {
			case got := <-w.runner.cancelled:
				if got != id {
					t.Errorf("cancelled %s, want %s", got, id)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("the runner's run was not cancelled")
			}
		})
	}
}
