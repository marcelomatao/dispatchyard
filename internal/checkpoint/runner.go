package checkpoint

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
)

// flushTimeout bounds the final checkpoints Run takes once it is stopped.
const flushTimeout = 10 * time.Second

// RunnerOptions configure NewRunner.
type RunnerOptions struct {
	// Customers lists the logs to checkpoint. It is called on every tick, so
	// a customer created while the runner runs is picked up. Required.
	Customers func(context.Context) ([]eventlog.CustomerID, error)
	// Logger receives a line for each checkpoint that could not be taken.
	// Nil discards them.
	Logger *slog.Logger
	// Taken and Failed, when set, are called once for each checkpoint taken
	// and each that could not be, such as to count them in metrics.
	Taken, Failed func()
	// Copy, when set, is called for each customer after its checkpoint is
	// due or taken, such as to copy its checkpoints to a locked bucket
	// (LockedCopy.Sync). A failure is logged and counted as Failed, and the
	// next call tries again.
	Copy func(context.Context, eventlog.CustomerID) error
}

// Runner takes the checkpoints of many customers' logs as its Checkpointer's
// policy says, on each tick, and a final one of each log that moved on when
// it stops. An error never stops it: each is logged and counted, and the
// next tick tries again.
type Runner struct {
	c    *Checkpointer
	opts RunnerOptions
	log  *slog.Logger
}

// NewRunner returns a Runner that takes checkpoints with c.
func NewRunner(c *Checkpointer, opts RunnerOptions) (*Runner, error) {
	if c == nil || opts.Customers == nil {
		return nil, fmt.Errorf("%w: runner needs a checkpointer and a list of customers", ErrInvalid)
	}
	log := opts.Logger
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return &Runner{c: c, opts: opts, log: log}, nil
}

// Run calls Tick on each tick until ctx is done or ticks is closed, then
// Flush, with up to ten seconds that ctx's end does not cut short, and
// returns. To cover every event, end it only once nothing more is appended.
func (r *Runner) Run(ctx context.Context, ticks <-chan time.Time) {
	defer func() {
		flushCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), flushTimeout)
		defer cancel()
		r.Flush(flushCtx)
	}()
	for {
		select {
		case <-ctx.Done():
			return
		case _, ok := <-ticks:
			if !ok {
				return
			}
			r.Tick(ctx)
		}
	}
}

// Tick takes a checkpoint of each customer's log that is due.
func (r *Runner) Tick(ctx context.Context) {
	r.each(ctx, "take", r.c.Tick)
}

// Flush takes a checkpoint of each customer's log that moved on since its
// latest checkpoint, whatever the policy says.
func (r *Runner) Flush(ctx context.Context) {
	r.each(ctx, "take the final", r.c.Flush)
}

func (r *Runner) each(ctx context.Context, what string,
	take func(context.Context, eventlog.CustomerID) (Checkpoint, bool, error),
) {
	customers, err := r.opts.Customers(ctx)
	if err != nil {
		r.fail(ctx, "list the customers to checkpoint", err)
		return
	}
	for _, c := range customers {
		_, ok, err := take(ctx, c)
		switch {
		case err != nil:
			r.fail(ctx, what+" checkpoint of a customer's log", err, "customer", string(c))
		case ok && r.opts.Taken != nil:
			r.opts.Taken()
		}
		if r.opts.Copy == nil {
			continue
		}
		if err := r.opts.Copy(ctx, c); err != nil {
			r.fail(ctx, "copy a customer's checkpoints", err, "customer", string(c))
		}
	}
}

func (r *Runner) fail(ctx context.Context, msg string, err error, args ...any) {
	r.log.ErrorContext(ctx, msg, append(args, "err", err)...)
	if r.opts.Failed != nil {
		r.opts.Failed()
	}
}
