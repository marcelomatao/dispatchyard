package answer

import (
	"context"
	"errors"
	"testing"

	"github.com/marcelomatao/dispatchyard/internal/blocker"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/store/memory"
	"github.com/marcelomatao/dispatchyard/internal/views"
)

// failingStore fails every read while failing is set.
type failingStore struct {
	*memory.Store
	failing bool
}

var (
	errStore   = errors.New("the store is down")
	errRefused = errors.New("refused")
)

func (s *failingStore) Read(ctx context.Context, c eventlog.CustomerID, from uint64, limit int) ([]eventlog.Event, error) {
	if s.failing {
		return nil, errStore
	}
	return s.Store.Read(ctx, c, from, limit)
}

// A refusal keeps a customer's runner; any other error drops it, so the
// next call starts again from the log instead of from a stopped runner.
func TestLogsKeepTheRunnerOnlyAfterARefusal(t *testing.T) {
	store := &failingStore{Store: memory.New()}
	l := newLogs(store)
	var first *views.Runner[*blocker.View]
	err := l.use("acme", func(r *views.Runner[*blocker.View]) error {
		first = r
		return refusal{errRefused}
	})
	if !errors.Is(err, errRefused) {
		t.Fatalf("a refusal: err = %v", err)
	}
	if err := l.use("acme", func(r *views.Runner[*blocker.View]) error {
		if r != first {
			t.Error("the runner was dropped after a refusal")
		}
		store.failing = true
		return r.CatchUp(t.Context())
	}); !errors.Is(err, errStore) {
		t.Fatalf("a failed read: err = %v", err)
	}
	store.failing = false
	if err := l.use("acme", func(r *views.Runner[*blocker.View]) error {
		if r == first {
			t.Error("the stopped runner was kept")
		}
		return r.CatchUp(t.Context())
	}); err != nil {
		t.Errorf("after the store came back: %v", err)
	}
	if err := l.append(t.Context(), "acme", func(*blocker.View) ([]eventlog.Event, error) {
		return nil, refusal{errRefused}
	}); !errors.Is(err, errRefused) {
		t.Errorf("append's refusal: err = %v", err)
	}
	if _, err := l.event(t.Context(), "acme", 1); err == nil {
		t.Error("an event past the end of the log was read")
	}
}
