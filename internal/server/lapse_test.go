package server

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/agentsession"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/lease"
	"github.com/marcelomatao/dispatchyard/internal/resource"
	"github.com/marcelomatao/dispatchyard/internal/store/memory"
)

// lockedClock is a clock a test moves, safe to read from the sweeper.
type lockedClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *lockedClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *lockedClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// The sweeper also releases the grants whose step did not start in time.
func TestSweeperLapsesGrants(t *testing.T) {
	const acme eventlog.CustomerID = "acme"
	store := memory.New()
	clock := &lockedClock{now: time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC)}
	ctx := t.Context()
	s, err := agentsession.New(store, agentsession.Options{Clock: clock.Now, HeartbeatEvery: time.Hour}).
		Register(ctx, agentsession.Agent{Customer: acme, Name: "build-bot", Owner: "ops"}, "")
	if err != nil {
		t.Fatal(err)
	}
	leases := lease.NewService(store, lease.Options{Clock: clock.Now})
	l, err := leases.Request(ctx, lease.Holder{Customer: acme, SessionID: s.ID, Agent: "build-bot", Owner: "ops"},
		lease.Step{Kind: "test", Repo: "r", Command: "make check"}, lease.Amounts{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := leases.Grant(ctx, acme, l.ID, "builder-1", ""); err != nil {
		t.Fatal(err)
	}
	head, err := store.Head(ctx, acme)
	if err != nil {
		t.Fatal(err)
	}

	ticks := make(chan time.Time)
	stop := AgentSessions{Store: store, Clock: clock.Now, Ticks: ticks}.startSweeper(ctx, []eventlog.CustomerID{acme}, nil)
	defer stop()
	clock.Advance(lease.DefaultGrantLapse)
	ticks <- clock.Now()
	wait, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := store.Wait(wait, acme, head.Seq); err != nil {
		t.Fatalf("no event after the sweep: %v", err)
	}
	var got lease.Lease
	if err := leases.Read(ctx, acme, func(v *lease.View) { got, _ = v.Lease(l.ID) }); err != nil {
		t.Fatal(err)
	}
	if got.State != lease.Released || got.Reason != lease.ReasonLapsed {
		t.Errorf("the lease after the sweep: %s (%s), want released as lapsed", got.State, got.Reason)
	}
}

// The MCP tools decide leases by the sessions' policy.
func TestMCPOptionsCarryTheLeasePolicy(t *testing.T) {
	p := lease.DefaultPolicy()
	p.PerAgent = 1
	if got := (AgentSessions{Policy: p}).mcpOptions("test", nil).LeasePolicy; got.PerAgent != 1 {
		t.Errorf("the MCP options decide by %+v, want the sessions' policy", got)
	}
}

// The sweeper marks a silent agent's session stale and asks the owner of
// its running lease what happened, holding the lease as it was.
func TestSweeperAsksTheOwnersOfSilentAgents(t *testing.T) {
	const acme eventlog.CustomerID = "acme"
	store := memory.New()
	clock := &lockedClock{now: time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC)}
	ctx := t.Context()
	s, err := agentsession.New(store, agentsession.Options{Clock: clock.Now, HeartbeatEvery: time.Minute}).
		Register(ctx, agentsession.Agent{Customer: acme, Name: "build-bot", Owner: "ops"}, "")
	if err != nil {
		t.Fatal(err)
	}
	leases := lease.NewService(store, lease.Options{Clock: clock.Now})
	l, err := leases.Request(ctx, lease.Holder{Customer: acme, SessionID: s.ID, Agent: "build-bot", Owner: "ops"},
		lease.Step{Kind: "test", Repo: "r", Command: "make check"}, lease.Amounts{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := leases.Grant(ctx, acme, l.ID, "builder-1", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := leases.Start(ctx, acme, "node:builder-1", l.ID); err != nil {
		t.Fatal(err)
	}
	ticks := make(chan time.Time)
	stop := AgentSessions{Store: store, Clock: clock.Now, Ticks: ticks}.startSweeper(ctx, []eventlog.CustomerID{acme}, nil)
	defer stop()
	clock.Advance(time.Hour)
	ticks <- clock.Now()
	ticks <- clock.Now() // the second tick waits for the first sweep to end
	var got lease.Lease
	if err := leases.Read(ctx, acme, func(v *lease.View) { got, _ = v.Lease(l.ID) }); err != nil {
		t.Fatal(err)
	}
	if got.State != lease.Running || got.Asked != lease.ReasonSilent {
		t.Errorf("the lease after the sweep: %s, asked %q; want running, its owner asked", got.State, got.Asked)
	}
}

// The sweeper takes back the lease on a machine that got tight.
func TestSweeperTakesBackFromTightMachines(t *testing.T) {
	const acme eventlog.CustomerID = "acme"
	store := memory.New()
	clock := &lockedClock{now: time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC)}
	ctx := t.Context()
	s, err := agentsession.New(store, agentsession.Options{Clock: clock.Now, HeartbeatEvery: time.Hour}).
		Register(ctx, agentsession.Agent{Customer: acme, Name: "build-bot", Owner: "ops"}, "")
	if err != nil {
		t.Fatal(err)
	}
	leases := lease.NewService(store, lease.Options{Clock: clock.Now})
	l, err := leases.Request(ctx, lease.Holder{Customer: acme, SessionID: s.ID, Agent: "build-bot", Owner: "ops"},
		lease.Step{Kind: "test", Repo: "r", Command: "make check"}, lease.Amounts{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := leases.Grant(ctx, acme, l.ID, "builder-1", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := leases.Start(ctx, acme, "node:builder-1", l.ID); err != nil {
		t.Fatal(err)
	}
	if err := resource.NewService(store, clock.Now).ReportMachine(ctx, acme, "node:builder-1", resource.Machine{
		Name: "builder-1", Memory: resource.Amount{Total: 100, Free: 2}, Disk: resource.Amount{Total: 100, Free: 100},
	}); err != nil {
		t.Fatal(err)
	}
	ticks := make(chan time.Time)
	stop := AgentSessions{Store: store, Clock: clock.Now, Ticks: ticks}.startSweeper(ctx, []eventlog.CustomerID{acme}, nil)
	defer stop()
	ticks <- clock.Now()
	ticks <- clock.Now() // the second tick waits for the first sweep to end
	var got lease.Lease
	if err := leases.Read(ctx, acme, func(v *lease.View) { got, _ = v.Lease(l.ID) }); err != nil {
		t.Fatal(err)
	}
	if got.State != lease.TakenBack {
		t.Errorf("the lease after the sweep: %s; want taken back", got.State)
	}
}

// The sweeper grants a queued step once room frees up.
func TestSweeperGrantsQueuedSteps(t *testing.T) {
	const acme eventlog.CustomerID = "acme"
	store := memory.New()
	ctx := t.Context()
	s, err := agentsession.New(store, agentsession.Options{HeartbeatEvery: time.Hour}).
		Register(ctx, agentsession.Agent{Customer: acme, Name: "build-bot", Owner: "ops"}, "")
	if err != nil {
		t.Fatal(err)
	}
	leases := lease.NewService(store, lease.Options{})
	l, err := leases.Request(ctx, lease.Holder{Customer: acme, SessionID: s.ID, Agent: "build-bot", Owner: "ops"},
		lease.Step{Kind: "test", Repo: "r", Command: "make check"}, lease.Amounts{})
	if err != nil || l.State != lease.Queued {
		t.Fatalf("with no machine: %+v, %v; want queued", l, err)
	}
	if err := resource.NewService(store, nil).ReportMachine(ctx, acme, "node:builder-1", resource.Machine{
		Name: "builder-1", Memory: resource.Amount{Total: 64 << 30, Free: 40 << 30},
		Disk: resource.Amount{Total: 500 << 30, Free: 300 << 30},
	}); err != nil {
		t.Fatal(err)
	}
	head, err := store.Head(ctx, acme)
	if err != nil {
		t.Fatal(err)
	}
	ticks := make(chan time.Time)
	stop := AgentSessions{Store: store, Ticks: ticks}.startSweeper(ctx, []eventlog.CustomerID{acme}, nil)
	defer stop()
	ticks <- time.Now()
	wait, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := store.Wait(wait, acme, head.Seq); err != nil {
		t.Fatalf("no event after the sweep: %v", err)
	}
	var got lease.Lease
	if err := leases.Read(ctx, acme, func(v *lease.View) { got, _ = v.Lease(l.ID) }); err != nil {
		t.Fatal(err)
	}
	if got.State != lease.Granted || got.Machine != "builder-1" {
		t.Errorf("after the sweep: %s on %q, want granted on builder-1", got.State, got.Machine)
	}
}
