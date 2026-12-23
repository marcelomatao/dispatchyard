package blocker_test

import (
	"context"
	"sync"
	"testing"

	"github.com/marcelomatao/dispatchyard/internal/blocker"
)

// Raised hears of each new blocker once, as the log keeps it, and of no
// repeat or refusal.
func TestServiceRaiseCallsRaisedForNewBlockersOnly(t *testing.T) {
	b := newBroker(t)
	var mu sync.Mutex
	var heard []blocker.Blocker
	b.blockers = blocker.NewService(b.store, b.keys, blocker.Options{Clock: b.clock.Now,
		Raised: func(_ context.Context, r blocker.Blocker) {
			mu.Lock()
			defer mu.Unlock()
			heard = append(heard, r)
		}})
	id := b.register(t, caller)
	first, err := b.blockers.Raise(t.Context(), caller, sessionInput(b, id))
	if err != nil {
		t.Fatal(err)
	}
	if again, err := b.blockers.Raise(t.Context(), caller, sessionInput(b, id)); err != nil || !again.Duplicate {
		t.Fatalf("the repeat: %+v, %v", again, err)
	}
	bad := sessionInput(b, id)
	bad.Level = "Z"
	if _, err := b.blockers.Raise(t.Context(), caller, bad); err == nil {
		t.Fatal("a bad level was recorded")
	}
	mu.Lock()
	defer mu.Unlock()
	if len(heard) != 1 || heard[0].ID != first.ID || heard[0].Customer != alice || heard[0].Question != input().Question {
		t.Errorf("Raised heard %+v, want the first blocker alone", heard)
	}
}
