package views_test

import (
	"errors"
	"sync"
	"testing"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/store/memory"
	"github.com/marcelomatao/dispatchyard/internal/views"
)

// Changes made at once, by two brokers' Logs on one store, all count.
func TestLogsKeepConcurrentChangesInOrder(t *testing.T) {
	store := memory.New()
	brokers := []*views.Logs[*kvView]{views.NewLogs(store, newKV), views.NewLogs(store, newKV)}
	const each = 4
	var wg sync.WaitGroup
	for _, l := range brokers {
		for range each {
			wg.Go(func() {
				err := l.Append(t.Context(), acme, func(*kvView) ([]eventlog.Event, error) {
					return []eventlog.Event{event(typeIncr, "n", "")}, nil
				})
				if err != nil {
					t.Errorf("Append: %v", err)
				}
			})
		}
	}
	wg.Wait()
	var n int64
	if err := brokers[0].Read(t.Context(), acme, func(v *kvView) error { n = v.Counters["n"]; return nil }); err != nil {
		t.Fatal(err)
	}
	if n != 2*each {
		t.Errorf("n = %d, want %d", n, 2*each)
	}
}

// A refusal comes back as it is and records nothing; after any other error
// the next call starts again from the log.
func TestLogsReturnARefusalAndRecoverFromAnError(t *testing.T) {
	store := memory.New()
	l := views.NewLogs(store, newKV)
	no := errors.New("no")
	err := l.Append(t.Context(), acme, func(*kvView) ([]eventlog.Event, error) { return nil, views.Refusal(no) })
	if err != no { //nolint:errorlint // the refusal itself, not one wrapping it
		t.Errorf("Append: %v, want the refusal's error itself", err)
	}
	if err := l.Read(t.Context(), acme, func(*kvView) error { return views.Refusal(no) }); err != no { //nolint:errorlint // as above
		t.Errorf("Read: %v, want the refusal's error itself", err)
	}
	broken := errors.New("broken")
	set := func(*kvView) ([]eventlog.Event, error) { return []eventlog.Event{event(typeSet, "a", "1")}, nil }
	err = l.Append(t.Context(), acme, func(*kvView) ([]eventlog.Event, error) { return nil, broken })
	if !errors.Is(err, broken) {
		t.Errorf("Append with a failed decision: %v", err)
	}
	if err := l.Append(t.Context(), acme, set); err != nil {
		t.Errorf("Append after a failed one: %v", err)
	}
	if h, err := store.Head(t.Context(), acme); err != nil || h.Seq != 1 {
		t.Errorf("the log is at %d, %v; want 1 event", h.Seq, err)
	}
}
