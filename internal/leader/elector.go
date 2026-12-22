package leader

import (
	"context"
	"errors"
	"log/slog"
	"time"
)

// DefaultTTL is how long a lease lasts unless renewed: a paused or lost
// leader is replaced within about this long.
const DefaultTTL = 15 * time.Second

// Leases keeps leader leases, as the Postgres store does.
type Leases interface {
	// TakeLease takes the lease called name for holder, for ttl, if it is
	// free or ran out, and returns its new term.
	TakeLease(ctx context.Context, name, holder string, ttl time.Duration) (uint64, bool, error)
	// RenewLease extends holder's lease of term by ttl, and returns false
	// when holder no longer holds it at term.
	RenewLease(ctx context.Context, name, holder string, term uint64, ttl time.Duration) (bool, error)
}

// Options configure Run.
type Options struct {
	// Name is the lease's name, and Holder this broker's, unique among the
	// brokers. Both are required.
	Name, Holder string
	// TTL is how long a lease lasts unless renewed; zero means DefaultTTL.
	TTL time.Duration
	// Ticks says when to try to take or renew the lease; nil means at once,
	// then on a ticker at a third of TTL.
	Ticks <-chan time.Time
	// Clock is this broker's clock, used to stop leading once a lease may
	// have run out; nil means time.Now.
	Clock func() time.Time
	// Logger receives a line when leading starts and stops; nil discards.
	Logger *slog.Logger
}

// Run tries to lead until ctx ends, then returns. Each time it takes the
// lease, it calls lead with the fence of its term and a context that ends
// when it stops leading: when a renewal is refused, or none succeeds
// before the lease may have run out, or lead returns by itself. It waits
// for lead to return before it tries to take the lease again.
func Run(ctx context.Context, leases Leases, opts Options, lead func(context.Context, Fence)) error {
	if opts.Name == "" || opts.Holder == "" || leases == nil || lead == nil {
		return errors.New("leader: Run needs leases, a lease name, a holder and a leader's work")
	}
	ttl, clock, log := opts.TTL, opts.Clock, opts.Logger
	if ttl == 0 {
		ttl = DefaultTTL
	}
	if clock == nil {
		clock = time.Now
	}
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	// With its own ticker, Run tries at once, then on each tick.
	ticks, now := opts.Ticks, opts.Ticks == nil
	if ticks == nil {
		t := time.NewTicker(ttl / 3)
		defer t.Stop()
		ticks = t.C
	}
	for {
		if !now {
			select {
			case <-ctx.Done():
				return nil
			case <-ticks:
			}
		}
		now = false
		sent := clock()
		term, ok, err := leases.TakeLease(ctx, opts.Name, opts.Holder, ttl)
		if err != nil {
			log.WarnContext(ctx, "leader: take the lease", "err", err)
			continue
		}
		if !ok {
			continue
		}
		f := Fence{Name: opts.Name, Term: term}
		log.InfoContext(ctx, "leading", "lease", f.Name, "term", f.Term, "holder", opts.Holder)
		hold(ctx, leases, opts.Holder, ttl, sent.Add(ttl), f, ticks, clock, log, lead)
		log.InfoContext(ctx, "stopped leading", "lease", f.Name, "term", f.Term)
	}
}

// hold runs lead under f while it renews the lease, until it is lost,
// ctx ends or lead returns; it returns once lead has.
func hold(ctx context.Context, leases Leases, holder string, ttl time.Duration, valid time.Time, f Fence,
	ticks <-chan time.Time, clock func() time.Time, log *slog.Logger, lead func(context.Context, Fence)) {
	leadCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		lead(leadCtx, f)
	}()
	defer func() {
		cancel()
		<-done
	}()
	for {
		select {
		case <-ctx.Done():
			return
		case <-done:
			return
		case <-ticks:
		}
		if !clock().Before(valid) {
			return // no renewal came through in time: the lease may be someone else's now
		}
		sent := clock()
		ok, err := leases.RenewLease(ctx, f.Name, holder, f.Term, ttl)
		switch {
		case err != nil:
			log.WarnContext(ctx, "leader: renew the lease", "term", f.Term, "err", err)
		case !ok:
			return
		default:
			valid = sent.Add(ttl)
		}
	}
}
