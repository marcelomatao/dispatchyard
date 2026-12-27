package views

import (
	"context"
	"errors"
	"fmt"
)

// ErrStopped is returned by WaitApplied when the runner stopped before it
// applied the event waited for. The error also wraps the reason it stopped.
var ErrStopped = errors.New("views: runner stopped")

// Run catches up with the log, then follows it: it waits on the store for new
// events and applies each as it arrives, until ctx ends or an error stops it.
// It runs in the caller's goroutine and starts none of its own, so nothing is
// left running once it returns. It always returns an error: the context's
// error when ctx ends, or what stopped it.
func (r *Runner[V]) Run(ctx context.Context) error {
	for {
		if err := ctx.Err(); err != nil {
			return r.stop(err)
		}
		if err := r.CatchUp(ctx); err != nil {
			return r.stop(err)
		}
		if err := r.store.Wait(ctx, r.customer, r.Anchor().Seq); err != nil {
			return r.stop(err)
		}
	}
}

// WaitApplied returns once the event at seq, or a later one, has been applied.
// It returns an error wrapping ErrStopped if the runner stops first, or the
// context's error when ctx ends first.
func (r *Runner[V]) WaitApplied(ctx context.Context, seq uint64) error {
	for {
		r.mu.Lock()
		applied, stopped, notify := r.anchor.Seq, r.err, r.notify
		r.mu.Unlock()
		switch {
		case applied >= seq:
			return nil
		case stopped != nil:
			return fmt.Errorf("%w at seq %d: %w", ErrStopped, applied, stopped)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-notify:
		}
	}
}
