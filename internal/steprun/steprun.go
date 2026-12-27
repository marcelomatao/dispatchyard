// Package steprun runs a leased step through the runner plugin of the
// machine its lease holds, for the agent that sent the step to the
// broker: it starts the lease, runs the step under the lease's cap, and
// passes on what the runner streams. A step whose lease is released or
// taken back while it runs is stopped.
package steprun

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"time"

	"google.golang.org/protobuf/types/known/durationpb"

	runnerv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/plugin/runner/v1"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/lease"
	"github.com/marcelomatao/dispatchyard/internal/stepsign"
)

// ErrNoRunner is the error of a lease whose machine no runner runs steps
// on: its step runs on the machine, under the node agent.
var ErrNoRunner = errors.New("steprun: no runner runs steps on the lease's machine")

// ErrRunner wraps what a runner plugin answered when it did not run, or
// did not finish, a step.
var ErrRunner = errors.New("steprun: the runner")

// DefaultWatchEvery is how often a running step's lease is looked at.
const DefaultWatchEvery = 2 * time.Second

// StopGrace is how long a step of a released lease has to end on TERM
// before the runner kills it.
const StopGrace = 10 * time.Second

// Runner is a runner plugin, by its name, and its client.
type Runner struct {
	Name   string
	Client runnerv1.RunnerClient
}

// Machine is a customer's machine, by its name in that customer's log:
// two customers may each have a builder-1.
type Machine struct {
	Customer eventlog.CustomerID
	Name     string
}

// Options configure a Service.
type Options struct {
	// Runners are the runner plugins, by the machines they run steps on.
	Runners map[Machine]Runner
	Lease   lease.Options
	// WatchEvery is how often a running step's lease is looked at; zero
	// means DefaultWatchEvery.
	WatchEvery time.Duration
	// Logger, when set, is where what failed beside a step goes.
	Logger *slog.Logger
}

// Service runs leased steps through runners.
type Service struct {
	leases  *lease.Service
	runners map[Machine]Runner
	every   time.Duration
	log     *slog.Logger
}

// New returns a Service on store.
func New(store eventlog.Store, opts Options) *Service {
	every := opts.WatchEvery
	if every <= 0 {
		every = DefaultWatchEvery
	}
	log := opts.Logger
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return &Service{leases: lease.NewService(store, opts.Lease), runners: opts.Runners, every: every, log: log}
}

// Has reports whether s runs any step.
func (s *Service) Has() bool { return s != nil && len(s.runners) > 0 }

// Step is what an agent sends to run: a program and its arguments, and the
// agent's signature of them, which the runner checks and the broker does
// not. Machine is the one a signed step's signature names.
type Step struct {
	Argv      []string
	Machine   string
	Signature stepsign.Signature
}

// OtherMachineError refuses a signed step whose signature does not name the
// machine its lease holds, Machine. The lease stays granted.
type OtherMachineError struct{ Machine string }

func (e *OtherMachineError) Error() string {
	return "steprun: the step is not signed for machine " + e.Machine + ", which its lease holds"
}

func (s Step) signature() *runnerv1.StepSignature {
	if len(s.Signature.Sig) == 0 {
		return nil
	}
	return &runnerv1.StepSignature{SignedAtUnixNano: s.Signature.At.UnixNano(), Ed25519: s.Signature.Sig}
}

// Run starts h's own granted lease id, which holds a machine a runner
// runs steps on, runs step there under the lease's cap, and sends each
// event the runner streams, Exited last. A step signed for another machine
// gives an OtherMachineError, and the lease stays granted. A lease that is not h's agent's
// gives lease.ErrNoLease; one not granted or holding no machine,
// lease.ErrMove; one whose machine has no runner, ErrNoRunner, and the
// lease stays granted. Once started, the lease is running whether the
// step runs or not: its agent releases it, as for any step.
func (s *Service) Run(ctx context.Context, h lease.Holder, id string, step Step,
	send func(*runnerv1.RunEvent) error) error {
	var l lease.Lease
	var ok bool
	if err := s.leases.Read(ctx, h.Customer, func(v *lease.View) { l, ok = v.Lease(id) }); err != nil {
		return fmt.Errorf("steprun: %w", err)
	}
	if !ok || h.Agent == "" || l.Agent != h.Agent {
		return lease.ErrNoLease
	}
	if l.Machine == "" || l.State != lease.Granted {
		return fmt.Errorf("%w: lease %s is %s on no machine or not granted", lease.ErrMove, id, l.State)
	}
	r, has := s.runners[Machine{Customer: h.Customer, Name: l.Machine}]
	if !has {
		return fmt.Errorf("%w: machine %s", ErrNoRunner, l.Machine)
	}
	if len(step.Signature.Sig) > 0 && step.Machine != l.Machine {
		return &OtherMachineError{Machine: l.Machine}
	}
	// The machine is checked again as the lease starts: a lease granted
	// elsewhere since the read is not started here.
	l, limit, err := s.leases.StartOnRunner(ctx, h, r.Name, l.Machine, id)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stream, err := r.Client.Run(ctx, &runnerv1.RunRequest{LeaseId: id, Customer: string(h.Customer), Machine: l.Machine, Argv: step.Argv, Signature: step.signature(),
		Caps: &runnerv1.Caps{MemoryHighBytes: limit.MemoryBytes, CpuMillis: limit.CPUMillis}})
	if err != nil {
		return fmt.Errorf("%w %s: %w", ErrRunner, r.Name, err)
	}
	stopped := make(chan struct{})
	go func() { defer close(stopped); s.watch(ctx, cancel, h.Customer, r, id) }()
	defer func() { cancel(); <-stopped }()
	for {
		e, err := stream.Recv()
		switch {
		case ctx.Err() != nil:
			return ctx.Err()
		case errors.Is(err, io.EOF):
			return fmt.Errorf("%w %s: the stream ended before the step said how it ended", ErrRunner, r.Name)
		case err != nil:
			return fmt.Errorf("%w %s: %w", ErrRunner, r.Name, err)
		}
		if pod := e.GetStarted().GetPodUid(); pod != "" {
			// The pod its node's agent holds at the lease's memory. A pod
			// that cannot be recorded would run with nothing holding it, so
			// its run is ended, which stops the step.
			if err := s.leases.Placed(context.WithoutCancel(ctx), h.Customer, r.Name, l.Machine, id, lease.Pod{
				UID: pod, Node: e.GetStarted().GetNode(), Limited: e.GetStarted().GetMemoryLimited()}); err != nil {
				s.log.WarnContext(ctx, "steprun: record a step's pod; the step is stopped", "lease_id", id, "err", err)
				return fmt.Errorf("%w %s: the step's pod could not be recorded for its node agent to hold, "+
					"so the step was stopped: %w", ErrRunner, r.Name, err)
			}
		}
		if x := e.GetExited(); x != nil && x.GetPeakMemoryBytes() > 0 {
			// The runner's measure, as a node agent's would be.
			if err := s.leases.Measured(context.WithoutCancel(ctx), h.Customer, l.Machine, id, x.GetPeakMemoryBytes()); err != nil &&
				!errors.Is(err, lease.ErrMove) {
				// The step ended all the same: say so.
				s.log.WarnContext(ctx, "steprun: record a step's peak", "lease_id", id, "err", err)
			}
		}
		if x := e.GetExited(); x != nil {
			outcome := lease.Succeeded
			if x.GetCode() != 0 {
				outcome = lease.Failed
			}
			if err := s.leases.OutcomeOn(context.WithoutCancel(ctx), h.Customer, r.Name, l.Machine, id, outcome); err != nil && !errors.Is(err, lease.ErrMove) {
				s.log.WarnContext(ctx, "steprun: record how a step went", "lease_id", id, "err", err)
			}
		}
		if err := send(e); err != nil {
			return err
		}
		if e.GetExited() != nil {
			return nil
		}
	}
}

// watch stops the step of lease id once the lease is released, or no longer
// known, as one released long ago is not, until ctx ends; when the runner cannot stop it, as when it has not yet begun the
// step, it cancels the run, which stops the step too. A lease taken back
// is not stopped: its owner is asked to hold or stop the step, as on a
// node agent's machine.
func (s *Service) watch(ctx context.Context, cancel context.CancelFunc, c eventlog.CustomerID, r Runner, id string) {
	t := time.NewTicker(s.every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		var state lease.State
		var known bool
		if err := s.leases.Read(ctx, c, func(v *lease.View) { l, ok := v.Lease(id); state, known = l.State, ok }); err != nil {
			continue
		}
		if !known || state == lease.Released {
			if _, err := r.Client.Stop(ctx, &runnerv1.StopRequest{LeaseId: id, Grace: durationpb.New(StopGrace)}); err != nil {
				cancel()
			}
			return
		}
	}
}
