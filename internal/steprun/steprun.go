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
	"time"

	"google.golang.org/protobuf/types/known/durationpb"

	runnerv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/plugin/runner/v1"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/lease"
)

// ErrNoRunner is the error of a lease whose machine no runner runs steps
// on: its step runs on the machine, under the node agent.
var ErrNoRunner = errors.New("steprun: no runner runs steps on the lease's machine")

// ErrRunner wraps what a runner plugin answered when it did not run, or
// did not finish, a step.
var ErrRunner = errors.New("steprun: the runner")

// DefaultWatchEvery is how often a running step's lease is looked at.
const DefaultWatchEvery = 2 * time.Second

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
}

// Service runs leased steps through runners.
type Service struct {
	leases  *lease.Service
	runners map[Machine]Runner
	every   time.Duration
}

// New returns a Service on store.
func New(store eventlog.Store, opts Options) *Service {
	every := opts.WatchEvery
	if every <= 0 {
		every = DefaultWatchEvery
	}
	return &Service{leases: lease.NewService(store, opts.Lease), runners: opts.Runners, every: every}
}

// Has reports whether s runs any step.
func (s *Service) Has() bool { return s != nil && len(s.runners) > 0 }

// Run starts h's own granted lease id, which holds a machine a runner
// runs steps on, runs argv there under the lease's cap, and sends each
// event the runner streams, Exited last. A lease that is not h's agent's
// gives lease.ErrNoLease; one not granted or holding no machine,
// lease.ErrMove; one whose machine has no runner, ErrNoRunner, and the
// lease stays granted. Once started, the lease is running whether the
// step runs or not: its agent releases it, as for any step.
func (s *Service) Run(ctx context.Context, h lease.Holder, id string, argv []string,
	send func(*runnerv1.RunEvent) error) error {
	var l lease.Lease
	var ok bool
	if err := s.leases.Read(ctx, h.Customer, func(v *lease.View) { l, ok = v.Lease(id) }); err != nil {
		return fmt.Errorf("steprun: %w", err)
	}
	if !ok || h.Agent == "" || l.Agent != h.Agent {
		return lease.ErrNoLease
	}
	r, has := s.runners[Machine{Customer: h.Customer, Name: l.Machine}]
	if l.Machine != "" && !has {
		return fmt.Errorf("%w: machine %s", ErrNoRunner, l.Machine)
	}
	l, limit, err := s.leases.StartOnRunner(ctx, h, r.Name, id)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stream, err := r.Client.Run(ctx, &runnerv1.RunRequest{LeaseId: id, Machine: l.Machine, Argv: argv,
		Caps: &runnerv1.Caps{MemoryHighBytes: limit.MemoryBytes, CpuMillis: limit.CPUMillis}})
	if err != nil {
		return fmt.Errorf("%w %s: %w", ErrRunner, r.Name, err)
	}
	stopped := make(chan struct{})
	go func() { defer close(stopped); s.watch(ctx, h.Customer, r, id) }()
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
		if x := e.GetExited(); x != nil && x.GetPeakMemoryBytes() > 0 {
			// The runner's measure, as a node agent's would be.
			if err := s.leases.Measured(context.WithoutCancel(ctx), h.Customer, l.Machine, id, x.GetPeakMemoryBytes()); err != nil &&
				!errors.Is(err, lease.ErrMove) {
				return fmt.Errorf("steprun: record the step's peak: %w", err)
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

// watch stops the step of lease id once the lease is no longer running,
// as when its owner releases it or it is taken back, until ctx ends.
func (s *Service) watch(ctx context.Context, c eventlog.CustomerID, r Runner, id string) {
	t := time.NewTicker(s.every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		var state lease.State
		if err := s.leases.Read(ctx, c, func(v *lease.View) { l, _ := v.Lease(id); state = l.State }); err != nil {
			continue
		}
		if state != lease.Running {
			_, _ = r.Client.Stop(ctx, &runnerv1.StopRequest{LeaseId: id, Grace: durationpb.New(10 * time.Second)})
			return
		}
	}
}
