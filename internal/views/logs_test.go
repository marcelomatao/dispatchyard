package views_test

import (
	"context"
	"errors"
	"slices"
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

// cutStore ends a read's context, with end, once pages reads were served, and
// notes where each read began.
type cutStore struct {
	eventlog.Store
	pages int
	end   context.CancelFunc
	from  []uint64
}

func (s *cutStore) Read(ctx context.Context, c eventlog.CustomerID, from uint64, limit int) ([]eventlog.Event, error) {
	s.from = append(s.from, from)
	if s.pages--; s.pages == -1 {
		s.end()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return s.Store.Read(ctx, c, from, limit)
}

// A read of the log that is cut short keeps the pages it read, and the next
// call goes on after them.
func TestACutReadGoesOnWhereItWas(t *testing.T) {
	store := memory.New()
	events := make([]eventlog.Event, 2*views.DefaultPageSize+10)
	for i := range events {
		events[i] = event(typeIncr, "n", "")
	}
	appendAll(t, store, eventlog.Anchor{}, seal(eventlog.Anchor{}, events))
	ctx, end := context.WithCancel(t.Context())
	defer end()
	cut := &cutStore{Store: store, pages: 1, end: end}
	l := views.NewLogs[*kvView](cut, newKV)
	read := func(ctx context.Context) (n int64, err error) {
		err = l.Read(ctx, acme, func(v *kvView) error { n = v.Counters["n"]; return nil })
		return n, err
	}
	if _, err := read(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("a read cut short: %v, want context.Canceled", err)
	}
	if n, err := read(t.Context()); err != nil || n != int64(len(events)) {
		t.Errorf("the next read: %d of %d events, %v", n, len(events), err)
	}
	if want := []uint64{1, 501, 501, 1001}; !slices.Equal(cut.from, want) {
		t.Errorf("the reads began at %v, want %v", cut.from, want)
	}
}
