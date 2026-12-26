package views_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/store/memory"
	"github.com/marcelomatao/dispatchyard/internal/views"
)

// Append decides from the view as of the log's head, seals the events after
// it, stores them and applies them.
func TestAppendDecidesFromTheHeadAndApplies(t *testing.T) {
	store := memory.New()
	appendAll(t, store, eventlog.Anchor{}, seal(eventlog.Anchor{}, []eventlog.Event{event(typeSet, "a", "1")}))
	r := views.New(store, acme, newKV)

	var seen string
	got, err := r.Append(t.Context(), func(v *kvView) ([]eventlog.Event, error) {
		seen = v.Values["a"]
		return []eventlog.Event{event(typeSet, "b", "2"), event(typeIncr, "c", "")}, nil
	})
	if err != nil {
		t.Fatalf("Append: %v", err)
	}
	if seen != "1" {
		t.Errorf("decide saw a=%q, want the log's 1", seen)
	}
	if len(got) != 2 || got[0].Seq != 2 || got[1].Seq != 3 {
		t.Fatalf("appended %+v, want seq 2 and 3", got)
	}
	stored, err := store.Read(t.Context(), acme, 1, 10)
	if err != nil {
		t.Fatal(err)
	}
	if err := eventlog.VerifyChain(eventlog.Anchor{}, stored); err != nil {
		t.Fatalf("the stored chain is broken: %v", err)
	}
	if s, a := runnerState(t, r); s != replay(t, stored) || a != stored[2].Anchor() {
		t.Errorf("view %s at seq %d, want the replay of the log at seq 3", s, a.Seq)
	}
}

// When another writer appends first, Append catches up and decides again,
// so its events always follow the state it decided from.
func TestAppendDecidesAgainAfterAConflict(t *testing.T) {
	store := memory.New()
	r := views.New(store, acme, newKV)
	calls := 0
	_, err := r.Append(t.Context(), func(v *kvView) ([]eventlog.Event, error) {
		calls++
		if calls == 1 {
			// Another broker writes between this decision and its append.
			appendAll(t, store, eventlog.Anchor{}, seal(eventlog.Anchor{}, []eventlog.Event{event(typeSet, "a", "x")}))
			return []eventlog.Event{event(typeSet, "a", "mine")}, nil
		}
		if v.Values["a"] != "x" {
			t.Errorf("second decision saw a=%q, want the other writer's x", v.Values["a"])
		}
		return []eventlog.Event{event(typeSet, "a", "after-x")}, nil
	})
	if err != nil {
		t.Fatalf("Append: %v", err)
	}
	if calls != 2 {
		t.Errorf("decide ran %d times, want 2", calls)
	}
	var a string
	r.Read(func(v *kvView, _ eventlog.Anchor) { a = v.Values["a"] })
	if a != "after-x" {
		t.Errorf("a=%q, want after-x", a)
	}
}

// A writer that always wins makes Append give up with the conflict rather
// than loop for ever.
func TestAppendGivesUpAfterRepeatedConflicts(t *testing.T) {
	store := memory.New()
	r := views.New(store, acme, newKV)
	head := eventlog.Anchor{}
	_, err := r.Append(t.Context(), func(*kvView) ([]eventlog.Event, error) {
		head = appendAll(t, store, head, seal(head, []eventlog.Event{event(typeIncr, "n", "")}))
		return []eventlog.Event{event(typeSet, "a", "lost")}, nil
	})
	if !errors.Is(err, eventlog.ErrConflict) {
		t.Fatalf("Append: %v, want ErrConflict", err)
	}
}

// Writers of several brokers on one busy log wait a little and take turns: none
// gives up, though each append takes time and another may come first.
func TestAppendOfManyWritersGivesUpNone(t *testing.T) {
	store := memory.New()
	var writers sync.WaitGroup
	for range 6 {
		writers.Go(func() {
			r := views.New(store, acme, newKV)
			for range 40 {
				_, err := r.Append(t.Context(), func(*kvView) ([]eventlog.Event, error) {
					time.Sleep(200 * time.Microsecond) // as a database would
					return []eventlog.Event{event(typeIncr, "n", "")}, nil
				})
				if err != nil {
					t.Error(err)
					return
				}
			}
		})
	}
	writers.Wait()
}

// A caller that has gone waits for no other try.
func TestAppendStopsTryingWhenItsCallerIsGone(t *testing.T) {
	store := memory.New()
	r := views.New(store, acme, newKV)
	ctx, cancel := context.WithCancel(t.Context())
	head, calls := eventlog.Anchor{}, 0
	_, err := r.Append(ctx, func(*kvView) ([]eventlog.Event, error) {
		if calls++; calls == 3 {
			cancel()
		}
		head = appendAll(t, store, head, seal(head, []eventlog.Event{event(typeIncr, "n", "")}))
		return []eventlog.Event{event(typeSet, "a", "lost")}, nil
	})
	if !errors.Is(err, context.Canceled) || calls != 3 {
		t.Errorf("Append: %v after %d decisions, want it to stop at the third", err, calls)
	}
}

// A decision of no events appends nothing; a decision's error is returned
// as it is; an event for another customer or an invalid one is refused.
func TestAppendRefusesWhatItCannotStore(t *testing.T) {
	boom := errors.New("refused by the domain")
	other := event(typeSet, "a", "1")
	other.Customer = "globex"
	invalid := event(typeSet, "a", "1")
	invalid.Actor = ""
	tests := map[string]struct {
		events  []eventlog.Event
		err     error
		wantErr error
	}{
		"nothing":          {},
		"a domain error":   {err: boom, wantErr: boom},
		"another customer": {events: []eventlog.Event{other}, wantErr: eventlog.ErrInvalid},
		"an invalid event": {events: []eventlog.Event{invalid}, wantErr: eventlog.ErrInvalid},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			store := memory.New()
			r := views.New(store, acme, newKV)
			got, err := r.Append(t.Context(), func(*kvView) ([]eventlog.Event, error) {
				return tc.events, tc.err
			})
			if !errors.Is(err, tc.wantErr) || (tc.wantErr == nil && err != nil) {
				t.Fatalf("Append: %v, want %v", err, tc.wantErr)
			}
			if len(got) != 0 {
				t.Errorf("returned %d events, want none", len(got))
			}
			if head, _ := store.Head(t.Context(), acme); head.Seq != 0 {
				t.Errorf("the log holds %d events, want none", head.Seq)
			}
		})
	}
}
