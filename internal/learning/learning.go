// Package learning runs the loops that learn from each customer's log: a
// loop reads what happened, and puts what it learned in the log as a
// versioned value (package learned). The leader runs them in batches, each
// loop by itself and with views of the log of its own, so that a loop that
// is slow or fails delays neither a lease nor another loop.
package learning

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/learned"
	"github.com/marcelomatao/dispatchyard/internal/lease"
)

const (
	// Every is how long after a batch a loop starts the next one.
	Every = 15 * time.Second
	// BatchTime is how long a loop may take to learn for one customer, once
	// it has read the log.
	BatchTime = time.Minute
)

// A Loop learns one kind of value.
type Loop interface {
	// Name is the loop's name, as its values have it.
	Name() string
	// Learn puts in force what customer c's log teaches, if it is new, and
	// returns how many values changed.
	Learn(ctx context.Context, c eventlog.CustomerID) (int, error)
}

// A Reader is a Loop that reads the log ahead of learning from it. The
// first read of a long log takes as long as it takes: BatchTime does not
// count it, and one that is cut short goes on where it was.
type Reader interface {
	Loop
	// ReadLog reads customer c's log up to its end.
	ReadLog(ctx context.Context, c eventlog.CustomerID) error
}

// Every loop reads its log before its batch.
var _ = []Reader{(*Sizes)(nil), (*Placement)(nil), (*Quota)(nil), (*Models)(nil), (*Changes)(nil)}

// readLog reads customer c's log up to its end into the views of leases and
// values.
func readLog(ctx context.Context, c eventlog.CustomerID, leases *lease.Service, values *learned.Service) error {
	if err := leases.Read(ctx, c, func(*lease.View) {}); err != nil {
		return fmt.Errorf("learning: read the leases: %w", err)
	}
	return readValues(ctx, c, values)
}

func readValues(ctx context.Context, c eventlog.CustomerID, values *learned.Service) error {
	if err := values.Read(ctx, c, func(*learned.View) {}); err != nil {
		return fmt.Errorf("learning: read the values: %w", err)
	}
	return nil
}

// All returns every loop on store, for brokers whose lease policy is policy.
func All(store eventlog.Store, clock func() time.Time, policy lease.Policy) []Loop {
	sizes, placement, models, changes := NewSizes(store, clock, policy), NewPlacement(store, clock), NewModels(store, clock, policy), NewChanges(store, clock)
	// One set of the leases serves them all: each would hold its own.
	placement.leases, models.leases, changes.leases = sizes.leases, sizes.leases, sizes.leases
	return []Loop{sizes, placement, NewQuota(store, clock), models, changes}
}

// Options configure Start.
type Options struct {
	Customers []eventlog.CustomerID
	// Every and BatchTime take the place of the constants, unless zero.
	Every, BatchTime time.Duration
	Logger           *slog.Logger
}

// Start runs each of loops, by itself, over the customers in turn until ctx
// ends or stop is called. stop waits for the loops to end, but no longer
// than wait: one that hangs is left behind.
func Start(ctx context.Context, loops []Loop, o Options) (stop func(wait time.Duration)) {
	if o.Every <= 0 {
		o.Every = Every
	}
	if o.BatchTime <= 0 {
		o.BatchTime = BatchTime
	}
	if o.Logger == nil {
		o.Logger = slog.New(slog.DiscardHandler)
	}
	ctx, cancel := context.WithCancel(ctx)
	var running sync.WaitGroup
	for _, l := range loops {
		running.Go(func() {
			for ctx.Err() == nil {
				for _, c := range o.Customers {
					n, err := learn(ctx, l, c, o.BatchTime)
					switch {
					case ctx.Err() != nil:
						return
					case err != nil:
						o.Logger.WarnContext(ctx, "learning: a batch failed", "loop", l.Name(), "customer", string(c), "err", err)
					case n > 0:
						o.Logger.InfoContext(ctx, "learning: new values", "loop", l.Name(), "customer", string(c), "values", n)
					}
				}
				select {
				case <-ctx.Done():
				case <-time.After(o.Every):
				}
			}
		})
	}
	return func(wait time.Duration) {
		cancel()
		done := make(chan struct{})
		go func() { running.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(wait):
			o.Logger.Warn("learning: a loop is still in a batch; left behind")
		}
	}
}

// learn runs one batch, which has limit once the log is read, and turns a
// panic in it into its error: a broken loop never takes the broker down.
func learn(ctx context.Context, l Loop, c eventlog.CustomerID, limit time.Duration) (n int, err error) {
	defer func() {
		if r := recover(); r != nil {
			n, err = 0, fmt.Errorf("the loop panicked: %v", r)
		}
	}()
	if r, ok := l.(Reader); ok {
		if err := r.ReadLog(ctx, c); err != nil {
			return 0, err
		}
	}
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	return l.Learn(ctx, c)
}
