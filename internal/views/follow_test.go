package views_test

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"testing"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/store/memory"
	"github.com/marcelomatao/dispatchyard/internal/views"
)

// startRun runs r in its own goroutine and returns a function that cancels it
// and returns what Run returned. The test waits for Run to end either way.
func startRun(t *testing.T, r *views.Runner[*kvView]) (stop func() error) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- r.Run(ctx) }()
	var result error
	stopped := false
	stop = func() error {
		if !stopped {
			cancel()
			result, stopped = <-done, true
		}
		return result
	}
	t.Cleanup(func() { _ = stop() })
	return stop
}

func waitApplied(t *testing.T, r *views.Runner[*kvView], seq uint64) {
	t.Helper()
	if err := r.WaitApplied(t.Context(), seq); err != nil {
		t.Fatalf("wait for seq %d: %v", seq, err)
	}
}

func TestRunFollowsNewEvents(t *testing.T) {
	s := memory.New()
	rng := rand.New(rand.NewPCG(11, 12))
	var events []eventlog.Event
	head := eventlog.Anchor{}
	r := views.New(s, acme, newKV, views.WithPageSize(3))
	stop := startRun(t, r)
	for range 5 {
		batch := randomEvents(rng, head, 4)
		head = appendAll(t, s, head, batch)
		events = append(events, batch...)
		waitApplied(t, r, head.Seq)
		if got, anchor := runnerState(t, r); got != replay(t, events) || anchor != head {
			t.Fatalf("after seq %d the view is %s at seq %d", head.Seq, got, anchor.Seq)
		}
	}
	if err := stop(); !errors.Is(err, context.Canceled) {
		t.Fatalf("run after cancel: got %v, want context.Canceled", err)
	}
}

func TestRunStopsWhenItsContextEnds(t *testing.T) {
	s := memory.New()
	head := appendAll(t, s, eventlog.Anchor{}, randomEvents(rand.New(rand.NewPCG(13, 14)), eventlog.Anchor{}, 5))
	r := views.New(s, acme, newKV)
	stop := startRun(t, r)
	waitApplied(t, r, head.Seq)
	if err := stop(); !errors.Is(err, context.Canceled) {
		t.Fatalf("run after cancel: got %v, want context.Canceled", err)
	}
	// A waiter for an event that never comes learns that the runner stopped.
	if err := r.WaitApplied(t.Context(), head.Seq+1); !errors.Is(err, views.ErrStopped) ||
		!errors.Is(err, context.Canceled) {
		t.Fatalf("wait on a stopped runner: got %v, want ErrStopped and context.Canceled", err)
	}

	// A context that has already ended stops Run before it reads anything.
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	fresh := views.New(s, acme, newKV)
	if err := fresh.Run(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("run with an ended context: got %v, want context.Canceled", err)
	}
}

func TestWaitAppliedEndsWithItsContext(t *testing.T) {
	r := views.New(memory.New(), acme, newKV)
	startRun(t, r)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := r.WaitApplied(ctx, 1); !errors.Is(err, context.Canceled) {
		t.Fatalf("wait with an ended context: got %v, want context.Canceled", err)
	}
	if err := r.WaitApplied(t.Context(), 0); err != nil {
		t.Fatalf("wait for seq 0: %v", err)
	}
}

func TestRunStopsAtABrokenChainWhileFollowing(t *testing.T) {
	s := memory.New()
	events := randomEvents(rand.New(rand.NewPCG(15, 16)), eventlog.Anchor{}, 6)
	head := appendAll(t, s, eventlog.Anchor{}, events[:3])
	r := views.New(tamperStore{Store: s, seq: 5, mode: "changed"}, acme, newKV)
	stop := startRun(t, r)
	waitApplied(t, r, head.Seq)
	appendAll(t, s, head, events[3:])
	var chainErr *eventlog.ChainError
	if err := r.WaitApplied(t.Context(), 6); !errors.Is(err, views.ErrStopped) || !errors.As(err, &chainErr) {
		t.Fatalf("wait past a broken event: got %v, want ErrStopped with a chain error", err)
	}
	if err := stop(); !errors.As(err, &chainErr) || chainErr.Seq != 5 {
		t.Fatalf("run over a broken event: got %v, want a chain error at seq 5", err)
	}
	if anchor := r.Anchor(); anchor != head {
		t.Fatalf("anchor after the break: got seq %d, want %d", anchor.Seq, head.Seq)
	}
}

// TestPropertyLiveEqualsRebuild is the plan's property: for random event
// streams appended in random batches while a runner follows them, the state
// built live equals the state a fresh runner rebuilds from the log, and both
// equal the events replayed by hand.
func TestPropertyLiveEqualsRebuild(t *testing.T) {
	for seed := range uint64(60) {
		t.Run(fmt.Sprintf("seed %d", seed), func(t *testing.T) {
			rng := rand.New(rand.NewPCG(seed, 99))
			s := memory.New()
			pageSize := rng.IntN(8) + 1
			live := views.New(s, acme, newKV, views.WithPageSize(pageSize))
			stop := startRun(t, live)

			var events []eventlog.Event
			head := eventlog.Anchor{}
			for n := rng.IntN(150); len(events) < n; {
				batch := randomEvents(rng, head, min(rng.IntN(10)+1, n-len(events)))
				head = appendAll(t, s, head, batch)
				events = append(events, batch...)
				if rng.IntN(3) == 0 {
					waitApplied(t, live, head.Seq)
				}
			}
			waitApplied(t, live, head.Seq)
			liveState, liveAnchor := runnerState(t, live)
			if err := stop(); !errors.Is(err, context.Canceled) {
				t.Fatalf("live runner: %v", err)
			}

			rebuilt := views.New(s, acme, newKV, views.WithPageSize(rng.IntN(8)+1))
			if err := rebuilt.CatchUp(t.Context()); err != nil {
				t.Fatalf("rebuild: %v", err)
			}
			rebuiltState, rebuiltAnchor := runnerState(t, rebuilt)
			want := replay(t, events)
			if liveState != want || rebuiltState != want {
				t.Fatalf("%d events, page size %d:\n live %s\n rebuilt %s\n replay %s",
					len(events), pageSize, liveState, rebuiltState, want)
			}
			if liveAnchor != head || rebuiltAnchor != head {
				t.Fatalf("anchors: live seq %d, rebuilt seq %d, head seq %d",
					liveAnchor.Seq, rebuiltAnchor.Seq, head.Seq)
			}
		})
	}
}
