package server

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/lease"
	"github.com/marcelomatao/dispatchyard/internal/resource"
	mcptransport "github.com/marcelomatao/dispatchyard/internal/transport/mcp"
)

// reportHereEvery is how often the broker reports the room of its own
// computer: well within lease.Policy's StaleAfter, and seldom enough for a
// log that one person keeps for years.
const reportHereEvery = time.Minute

// ThisMachine is the computer that a local-mode broker runs on, which does
// for itself what a node agent does on a machine of a cluster.
type ThisMachine struct {
	// Name is the machine's in the log.
	Name string
	// Meter measures its room: node.Meter.
	Meter interface {
		Measure(ctx context.Context) (resource.Machine, error)
	}
	// Every is how often its room is reported; zero means once a minute.
	Every time.Duration
}

// here starts the leases on m for the MCP socket, or nil with no m or log.
func (a AgentSessions) here(m *ThisMachine) *mcptransport.HereOptions {
	if m == nil || a.Store == nil {
		return nil
	}
	return &mcptransport.HereOptions{Machine: m.Name,
		Leases: lease.NewService(a.Store, lease.Options{Clock: a.Clock, Policy: a.Policy})}
}

// only is p for a broker whose steps run on m alone: a grant on the name this
// computer had before would be one that nothing can start.
func (m *ThisMachine) only(p lease.Policy) lease.Policy {
	if m == nil {
		return p
	}
	if p.Floors == nil {
		p = lease.DefaultPolicy()
	}
	p.OnlyMachine = m.Name
	return p
}

// report reports m's room in customer c's log, at once and then again and
// again until ctx is done or stop is called, which waits for the last one.
func (m *ThisMachine) report(ctx context.Context, c eventlog.CustomerID, a AgentSessions, log *slog.Logger) (stop func()) {
	if m == nil || a.Store == nil {
		return func() {}
	}
	every := m.Every
	if every <= 0 {
		every = reportHereEvery
	}
	to := resource.NewService(a.Store, a.Clock)
	ctx, cancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	wg.Go(func() {
		t := time.NewTicker(every)
		defer t.Stop()
		failing := false
		for {
			room, err := m.Meter.Measure(ctx)
			if err == nil {
				room.Name = m.Name
				err = to.ReportMachine(ctx, c, "machine:"+m.Name, room)
			}
			// Said once, not every minute.
			if err != nil && !failing && ctx.Err() == nil {
				log.WarnContext(ctx, "this computer's room was not reported, so no step is granted on it until it is", "machine", m.Name, "err", err)
			}
			failing = err != nil
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
		}
	})
	return func() { cancel(); wg.Wait() }
}
