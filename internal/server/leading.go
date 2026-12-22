package server

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/leader"
)

// leaderLease is the name of the lease the brokers of a cluster hold to
// schedule.
const leaderLease = "scheduler"

// Leading configures which broker of a cluster schedules: the one holding
// the leader lease. Only it runs the sweeper, which lapses grants, asks the
// owners of silent agents and takes leases back, and takes the
// checkpoints; every log write it makes as leader is fenced by its term.
type Leading struct {
	// Leases keeps the lease, as the Postgres store does. Nil means this
	// broker always leads, as a single broker does.
	Leases leader.Leases
	// Holder names this broker among the cluster's brokers; required with
	// Leases.
	Holder string
	// TTL is how long the lease lasts unless renewed; zero means
	// leader.DefaultTTL.
	TTL time.Duration
	// Ticks, when set, says when to take or renew the lease, in place of a
	// ticker. Tests drive the election with it.
	Ticks <-chan time.Time
}

// start runs work while this broker leads, with a store whose every
// append is fenced by the leader's term, until stop is called; stop ends
// the work and waits for it. ctx's end does not stop it: the server stops
// it once its listener is closed, so the final checkpoints cover every
// event.
func (l Leading) start(ctx context.Context, store eventlog.Store, log *slog.Logger,
	work func(ctx context.Context, store eventlog.Store)) (stop func(), _ error) {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	runCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	done := make(chan struct{})
	if l.Leases == nil {
		go func() {
			defer close(done)
			work(runCtx, store)
		}()
		return func() { cancel(); <-done }, nil
	}
	if l.Holder == "" {
		cancel()
		return nil, errors.New("server: leader election needs this broker's name")
	}
	go func() {
		defer close(done)
		err := leader.Run(runCtx, l.Leases, leader.Options{Name: leaderLease, Holder: l.Holder, TTL: l.TTL,
			Ticks: l.Ticks, Logger: log}, func(ctx context.Context, f leader.Fence) {
			work(ctx, leader.Fenced(store, f))
		})
		if err != nil {
			log.ErrorContext(ctx, "leader election stopped", "err", err)
		}
	}()
	return func() { cancel(); <-done }, nil
}
