package agentsession

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
)

// SweeperOptions configure NewSweeper.
type SweeperOptions struct {
	// Clock says when it is. Nil means time.Now.
	Clock func() time.Time
	// Customers are the customers whose sessions are swept.
	Customers []eventlog.CustomerID
	// Logger receives a line for each sweep that fails. Nil discards them.
	Logger *slog.Logger
}

// Sweeper marks stale the sessions whose heartbeats stopped. It decides
// from each log's head, so several sweepers on one log, one per broker,
// never mark a session twice or mark one a heartbeat just kept alive. It
// is safe for concurrent use.
type Sweeper struct {
	logs      *logs
	clock     func() time.Time
	customers []eventlog.CustomerID
	log       *slog.Logger
}

// NewSweeper returns a Sweeper on store.
func NewSweeper(store eventlog.Store, opts SweeperOptions) *Sweeper {
	w := &Sweeper{logs: newLogs(store), clock: opts.Clock, customers: slices.Clone(opts.Customers), log: opts.Logger}
	if w.clock == nil {
		w.clock = time.Now
	}
	if w.log == nil {
		w.log = slog.New(slog.DiscardHandler)
	}
	return w
}

// Sweep marks stale, with one event each, the live sessions whose deadline
// has passed, in every customer's log, and returns how many it marked. A
// customer whose log fails does not stop the others; the errors are
// returned together.
func (w *Sweeper) Sweep(ctx context.Context) (int, error) {
	marked := 0
	var errs []error
	for _, c := range w.customers {
		events, err := w.logs.append(ctx, c, func(v *View) ([]eventlog.Event, error) {
			now := w.clock()
			var events []eventlog.Event
			for _, s := range v.Due(now) {
				events = append(events, stale(c, s.ID, s.StaleAt, now))
			}
			return events, nil
		}, func(*View) {})
		if err != nil {
			errs = append(errs, fmt.Errorf("agentsession: sweep %q: %w", c, err))
			continue
		}
		marked += len(events)
	}
	return marked, errors.Join(errs...)
}

// Run sweeps at every tick until ctx ends, then returns its error. A sweep
// that fails is logged and tried again at the next tick.
func (w *Sweeper) Run(ctx context.Context, ticks <-chan time.Time) error {
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticks:
			if _, err := w.Sweep(ctx); err != nil && ctx.Err() == nil {
				w.log.WarnContext(ctx, "agent sessions: sweep for stale sessions", "err", err)
			}
		}
	}
}
