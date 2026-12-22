package server

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/store/memory"
)

// grantingLeases gives the lease to whoever asks, and counts the asks.
type grantingLeases struct{ takes chan string }

func (l grantingLeases) TakeLease(_ context.Context, _, holder string, _ time.Duration) (uint64, bool, error) {
	l.takes <- holder
	return 1, true, nil
}

func (grantingLeases) RenewLease(context.Context, string, string, uint64, time.Duration) (bool, error) {
	return true, nil
}

// A broker with no leases leads at once, with the store as it is; one
// with leases leads only once it holds the lease, under its name; one with
// leases but no name does not start. Stopping ends the work.
func TestLeadingRunsTheWorkWhileLeading(t *testing.T) {
	store := memory.New()
	got := make(chan eventlog.Store, 1)
	ended := make(chan struct{}, 1)
	work := func(ctx context.Context, s eventlog.Store) {
		got <- s
		<-ctx.Done()
		ended <- struct{}{}
	}
	stop, err := Leading{}.start(t.Context(), store, nil, work)
	if err != nil {
		t.Fatal(err)
	}
	if s := <-got; s != eventlog.Store(store) {
		t.Error("a lone broker's work got another store")
	}
	stop()
	<-ended

	if _, err := (Leading{Leases: grantingLeases{}}).start(t.Context(), store, nil, work); err == nil {
		t.Error("leader election started with no name for this broker")
	}
	leases, ticks := grantingLeases{takes: make(chan string, 1)}, make(chan time.Time)
	stop, err = Leading{Leases: leases, Holder: "broker-a", Ticks: ticks}.start(t.Context(), store, slog.New(slog.DiscardHandler), work)
	if err != nil {
		t.Fatal(err)
	}
	ticks <- time.Time{}
	if h := <-leases.takes; h != "broker-a" {
		t.Errorf("the lease was taken for %q", h)
	}
	<-got
	stop()
	<-ended
}
