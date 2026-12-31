package server

import (
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/agentsession"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/learned"
	"github.com/marcelomatao/dispatchyard/internal/lease"
	"github.com/marcelomatao/dispatchyard/internal/resource"
	"github.com/marcelomatao/dispatchyard/internal/store/memory"
)

// The leader learns a step's size from its runs, and stops without waiting
// for the next batch.
func TestTheLeaderLearnsSizes(t *testing.T) {
	const acme = eventlog.CustomerID("acme")
	store := memory.New()
	if err := resource.NewService(store, nil).ReportMachine(t.Context(), acme, "node:big", resource.Machine{Name: "big",
		Memory: resource.Amount{Total: 1 << 40, Free: 1 << 39}, Disk: resource.Amount{Total: 1 << 43, Free: 1 << 42}}); err != nil {
		t.Fatal(err)
	}
	s, err := agentsession.New(store, agentsession.Options{}).Register(t.Context(), agentsession.Agent{Customer: acme, Name: "bot"}, "")
	if err != nil {
		t.Fatal(err)
	}
	h, step := lease.Holder{Customer: acme, SessionID: s.ID, Agent: "bot"}, lease.Step{Kind: "test", Repo: "shop", Command: "make check"}
	leases := lease.NewService(store, lease.Options{})
	l, err := leases.Request(t.Context(), h, step, lease.Amounts{})
	if err != nil {
		t.Fatal(err)
	}
	_, limit, err := leases.StartOn(t.Context(), acme, "big", l.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := leases.MeasuredUse(t.Context(), acme, "big", l.ID, limit.MemoryBytes); err != nil {
		t.Fatal(err)
	}
	if _, err := leases.Release(t.Context(), h, l.ID, lease.Amounts{}, lease.Change{}); err != nil {
		t.Fatal(err)
	}
	stop := AgentSessions{Store: store, Ticks: make(chan time.Time)}.startSweeper(t.Context(), []eventlog.CustomerID{acme}, nil)
	values := learned.NewService(store, nil)
	for end := time.Now().Add(10 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		var got learned.Learned
		if err := values.Read(t.Context(), acme, func(v *learned.View) { got, _ = v.Of(lease.SizesLoop, lease.SizeOf(step)...) }); err != nil {
			t.Fatal(err)
		}
		if got.Last == 1 {
			break
		}
		if time.Now().After(end) {
			t.Fatal("the leader learned nothing from a run at its cap")
		}
	}
	began := time.Now()
	stop()
	if took := time.Since(began); took > learningStops {
		t.Errorf("stopping took %s", took)
	}
}
