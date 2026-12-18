package agentsession

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/store/memory"
)

func newSweeper(store eventlog.Store, clock *fakeClock, customers ...eventlog.CustomerID) *Sweeper {
	return NewSweeper(store, SweeperOptions{Clock: clock.Now, Customers: customers})
}

func sweep(t *testing.T, w *Sweeper) int {
	t.Helper()
	n, err := w.Sweep(t.Context())
	if err != nil {
		t.Fatalf("Sweep: %v", err)
	}
	return n
}

// A session is marked stale, once, when its deadline has passed with no
// heartbeat, and not a moment before.
func TestSweepMarksASessionStaleWhenItsHeartbeatsStop(t *testing.T) {
	store, clock := memory.New(), newFakeClock()
	s := newService(t, store, clock)
	w := newSweeper(store, clock, acme)
	reg, err := s.Register(t.Context(), buildBot(), "")
	if err != nil {
		t.Fatal(err)
	}
	clock.Advance(29 * time.Second)
	if n := sweep(t, w); n != 0 {
		t.Errorf("marked %d sessions a second before the deadline", n)
	}
	clock.Advance(time.Second)
	if n := sweep(t, w); n != 1 {
		t.Errorf("marked %d sessions at the deadline, want 1", n)
	}
	clock.Advance(time.Minute)
	if n := sweep(t, w); n != 0 {
		t.Errorf("marked %d sessions again", n)
	}
	if types := logTypes(t, store, acme); len(types) != 2 || types[1] != "stale" {
		t.Errorf("log %v, want a registration and one stale mark", types)
	}
	var got Session
	if err := s.Read(t.Context(), acme, func(v *View) { got, _ = v.Session(reg.ID) }); err != nil {
		t.Fatal(err)
	}
	if !got.Stale || got.MarkedStaleAt != t0.Add(30*time.Second) {
		t.Errorf("the service's view of the session: %+v", got)
	}
}

// Heartbeats in time keep a session from being marked, even when the
// sweeper last looked at the log before them: it decides from the log's
// head, not from what it saw last.
func TestSweepDecidesFromTheLogsHead(t *testing.T) {
	store, clock := memory.New(), newFakeClock()
	s := newService(t, store, clock)
	w := newSweeper(store, clock, acme)
	reg, err := s.Register(t.Context(), buildBot(), "")
	if err != nil {
		t.Fatal(err)
	}
	sweep(t, w) // the sweeper's view now holds the registration
	for range 5 {
		clock.Advance(25 * time.Second)
		if _, err := s.Heartbeat(t.Context(), buildBot(), reg.ID, ""); err != nil {
			t.Fatal(err)
		}
	}
	clock.Advance(29 * time.Second)
	if n := sweep(t, w); n != 0 {
		t.Errorf("marked %d sessions that heartbeat in time", n)
	}
	// A second sweeper on the same log, as another broker runs, agrees.
	if n := sweep(t, newSweeper(store, clock, acme)); n != 0 {
		t.Errorf("another sweeper marked %d", n)
	}
	clock.Advance(time.Second)
	if n := sweep(t, w) + sweep(t, newSweeper(store, clock, acme)); n != 1 {
		t.Errorf("two sweepers marked %d stale in all, want 1", n)
	}
}

// failingStore fails every read of one customer's log.
type failingStore struct {
	eventlog.Store
	broken eventlog.CustomerID
}

var errBrokenLog = errors.New("the disk is gone")

func (s failingStore) Read(ctx context.Context, c eventlog.CustomerID, from uint64, limit int) ([]eventlog.Event, error) {
	if c == s.broken {
		return nil, errBrokenLog
	}
	return s.Store.Read(ctx, c, from, limit)
}

// One customer's broken log does not stop the others being swept.
func TestSweepGoesOnPastACustomerItCannotRead(t *testing.T) {
	clock := newFakeClock()
	store := failingStore{Store: memory.New(), broken: "globex"}
	s := newService(t, store, clock)
	if _, err := s.Register(t.Context(), buildBot(), ""); err != nil {
		t.Fatal(err)
	}
	clock.Advance(time.Hour)
	n, err := newSweeper(store, clock, "globex", acme).Sweep(t.Context())
	if !errors.Is(err, errBrokenLog) {
		t.Errorf("Sweep: %v, want the broken log's error", err)
	}
	if n != 1 {
		t.Errorf("marked %d of acme's sessions, want 1", n)
	}
}

// Run sweeps at each tick it is given, and returns when its context ends.
func TestRunSweepsAtEachTick(t *testing.T) {
	store, clock := memory.New(), newFakeClock()
	s := newService(t, store, clock)
	if _, err := s.Register(t.Context(), buildBot(), ""); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	ticks := make(chan time.Time)
	done := make(chan error, 1)
	go func() { done <- newSweeper(store, clock, acme).Run(ctx, ticks) }()

	clock.Advance(time.Minute)
	ticks <- clock.Now()
	waitCtx, stop := context.WithTimeout(t.Context(), 10*time.Second)
	defer stop()
	if err := store.Wait(waitCtx, acme, 1); err != nil {
		t.Fatalf("no stale mark after a tick: %v", err)
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Errorf("Run: %v, want context.Canceled", err)
	}
	if types := logTypes(t, store, acme); len(types) != 2 || types[1] != "stale" {
		t.Errorf("log %v", types)
	}
}
