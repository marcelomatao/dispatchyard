package server

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/lease"
	"github.com/marcelomatao/dispatchyard/internal/resource"
	"github.com/marcelomatao/dispatchyard/internal/store/memory"
)

// failingMeter fails its first measurements, then gives a room.
type failingMeter struct {
	mu    sync.Mutex
	fails int
}

func (m *failingMeter) Measure(context.Context) (resource.Machine, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.fails > 0 {
		m.fails--
		return resource.Machine{}, errors.New("no meter")
	}
	return resource.Machine{Memory: resource.Amount{Total: 8 << 30, Free: 6 << 30}, Disk: resource.Amount{Total: 9 << 30, Free: 9 << 30}}, nil
}

// The broker reports its own computer once a minute, says once that it
// can't, and stops with the server.
func TestThisMachineIsReported(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := memory.New()
		var said strings.Builder
		m := &ThisMachine{Name: "laptop", Meter: &failingMeter{fails: 3}}
		stop := m.report(t.Context(), "local", AgentSessions{Store: store}, slog.New(slog.NewTextHandler(&said, nil)))
		time.Sleep(5*time.Minute + time.Second)
		stop()
		time.Sleep(5 * time.Minute)
		events, err := store.Read(t.Context(), "local", 1, 100)
		if err != nil {
			t.Fatal(err)
		}
		if len(events) != 3 || events[0].Subject != "laptop" || events[0].Actor != "machine:laptop" {
			t.Errorf("%d reports, want 3 of laptop: %+v", len(events), events)
		}
		if n := strings.Count(said.String(), "was not reported"); n != 1 {
			t.Errorf("said %d times that it was not, want once:\n%s", n, said.String())
		}
	})
}

func TestNoMachineReportsNothing(t *testing.T) {
	var none *ThisMachine
	none.report(t.Context(), "local", AgentSessions{Store: memory.New()}, slog.New(slog.DiscardHandler))()
	if got := (AgentSessions{Store: memory.New()}).here(nil); got != nil {
		t.Errorf("here(nil) = %+v", got)
	}
}

func TestThisMachineIsTheOnlyOne(t *testing.T) {
	if p := (&ThisMachine{Name: "laptop"}).only(lease.Policy{}); p.OnlyMachine != "laptop" || p.Floors["build"].MemoryBytes == 0 {
		t.Errorf("the policy = %+v", p)
	}
	if p := (*ThisMachine)(nil).only(lease.Policy{PerAgent: 3}); p.OnlyMachine != "" || p.PerAgent != 3 {
		t.Errorf("with no machine, the policy = %+v", p)
	}
}
