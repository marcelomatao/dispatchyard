package steprun

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	runnerv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/plugin/runner/v1"
	pluginv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/plugin/v1"
	"github.com/marcelomatao/dispatchyard/internal/agentsession"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/lease"
	"github.com/marcelomatao/dispatchyard/internal/plugins/runner"
	"github.com/marcelomatao/dispatchyard/internal/store/memory"
)

const acme = eventlog.CustomerID("acme")

// fakeRunner streams a step's start, its output and its end, or, told to
// hold, waits until it is stopped.
type fakeRunner struct {
	pluginv1.UnimplementedPluginServer
	runnerv1.UnimplementedRunnerServer
	mu      sync.Mutex
	got     *runnerv1.RunRequest
	hold    bool
	stopped chan string
}

func (f *fakeRunner) Run(r *runnerv1.RunRequest, s grpc.ServerStreamingServer[runnerv1.RunEvent]) error {
	f.mu.Lock()
	f.got = r
	hold := f.hold
	f.mu.Unlock()
	if err := s.Send(&runnerv1.RunEvent{Event: &runnerv1.RunEvent_Started{Started: &runnerv1.Started{Unit: "u"}}}); err != nil {
		return err
	}
	if hold {
		select {
		case <-f.stopped:
		case <-s.Context().Done():
			return s.Context().Err()
		}
		return s.Send(&runnerv1.RunEvent{Event: &runnerv1.RunEvent_Exited{Exited: &runnerv1.Exited{Code: -1, Signal: "TERM"}}})
	}
	_ = s.Send(&runnerv1.RunEvent{Event: &runnerv1.RunEvent_Output{Output: &runnerv1.Output{Data: []byte("hi")}}})
	return s.Send(&runnerv1.RunEvent{Event: &runnerv1.RunEvent_Exited{Exited: &runnerv1.Exited{Code: 3, PeakMemoryBytes: 4096}}})
}

func (f *fakeRunner) Stop(_ context.Context, r *runnerv1.StopRequest) (*runnerv1.StopResponse, error) {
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
	f := &fakeRunner{stopped: make(chan string, 1)}
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() { served <- runner.Serve(ctx, filepath.Join(dir, "s"), f) }()
	t.Cleanup(func() { cancel(); <-served })
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		if _, err := os.Stat(filepath.Join(dir, "s")); err == nil {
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
	if err := w.svc.Run(t.Context(), h, id, []string{"make"}, func(e *runnerv1.RunEvent) error {
		events = append(events, e)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(events) != 3 || events[2].GetExited().GetCode() != 3 {
		t.Errorf("events %v", events)
	}
	if g := w.runner.got; g.GetMachine() != "builder-1" || g.GetArgv()[0] != "make" || g.GetCaps().GetMemoryHighBytes() < 1<<30 {
		t.Errorf("the runner was asked %v", g)
	}
	if l := w.lease(t, id); l.State != lease.Running || l.Peak == nil || *l.Peak != 4096 {
		t.Errorf("the lease: %s, peak %v", l.State, l.Peak)
	}
}

// Another agent's lease, and one whose machine has no runner, are
// refused, and the lease stays granted.
func TestRunRefusesWhatItCannotRun(t *testing.T) {
	w := newWorld(t)
	h := w.holder(t, "build-bot")
	id := w.granted(t, h, "builder-1")
	none := func(*runnerv1.RunEvent) error { return nil }
	if err := w.svc.Run(t.Context(), w.holder(t, "docs-bot"), id, []string{"make"}, none); !errors.Is(err, lease.ErrNoLease) {
		t.Errorf("another agent's lease: %v, want ErrNoLease", err)
	}
	// Another customer's builder-1 is another machine, with no runner.
	globex := w.holderOf(t, "globex", "build-bot")
	if err := w.svc.Run(t.Context(), globex, w.granted(t, globex, "builder-1"), []string{"make"}, none); !errors.Is(err, ErrNoRunner) {
		t.Errorf("another customer's machine of the same name: %v, want ErrNoRunner", err)
	}
	other := w.granted(t, h, "builder-9")
	if err := w.svc.Run(t.Context(), h, other, []string{"make"}, none); !errors.Is(err, ErrNoRunner) {
		t.Errorf("a machine with no runner: %v, want ErrNoRunner", err)
	}
	for _, l := range []string{id, other} {
		if s := w.lease(t, l).State; s != lease.Granted {
			t.Errorf("lease %s is %s, want still granted", l, s)
		}
	}
}

// A step whose lease is released while it runs is stopped.
func TestRunStopsTheStepOfAReleasedLease(t *testing.T) {
	w := newWorld(t)
	w.runner.hold = true
	h := w.holder(t, "build-bot")
	id := w.granted(t, h, "builder-1")
	done := make(chan error, 1)
	go func() {
		done <- w.svc.Run(t.Context(), h, id, []string{"make"}, func(*runnerv1.RunEvent) error { return nil })
	}()
	for deadline := time.Now().Add(5 * time.Second); w.lease(t, id).State != lease.Running; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the lease never started")
		}
	}
	if _, err := w.leases.Release(t.Context(), h, id, lease.Amounts{}, lease.Change{}); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("Run = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the step of a released lease was not stopped")
	}
}
