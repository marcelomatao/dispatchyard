// Package storetest is the conformance suite every eventlog.Store must pass.
// Each store's own tests call Run with a constructor for a fresh, empty store.
package storetest

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
)

// Run runs the whole suite against stores made by newStore. Each subtest gets
// its own store.
func Run(t *testing.T, newStore func(t *testing.T) eventlog.Store) {
	tests := map[string]func(*testing.T, eventlog.Store){
		"EmptyStore":            testEmptyStore,
		"AppendAndRead":         testAppendAndRead,
		"ReadRanges":            testReadRanges,
		"StaleAnchorConflicts":  testStaleAnchorConflicts,
		"BatchMustContinue":     testBatchMustContinue,
		"BatchIsAllOrNothing":   testBatchIsAllOrNothing,
		"CustomersAreSeparate":  testCustomersAreSeparate,
		"ConcurrentAppendsRace": testConcurrentAppendsRace,
		"WaitForNewEvents":      testWaitForNewEvents,
		"ImportIsOneAppend":     testImportIsOneAppend,
		"ImportOfAnEmptyLog":    testImportOfAnEmptyLog,
		"ImportHoldsTheLog":     testImportHoldsTheLog,
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) { test(t, newStore(t)) })
	}
}

// Events returns n valid events for customer, sealed after anchor.
func Events(customer eventlog.CustomerID, anchor eventlog.Anchor, n int) []eventlog.Event {
	events := make([]eventlog.Event, n)
	for i := range events {
		seq := anchor.Seq + uint64(i) + 1
		e := eventlog.Event{
			ID:              fmt.Sprintf("%s-%d", customer, seq),
			Source:          "/storetest",
			Type:            "dev.dispatchyard.storetest",
			Subject:         fmt.Sprintf("item %d", seq),
			Time:            time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC).Add(time.Duration(i+1) * (time.Second + time.Microsecond)),
			DataContentType: "application/json",
			Customer:        customer,
			Actor:           "storetest",
			SchemaVersion:   1,
		}
		if seq%2 == 0 {
			e.Data = []byte(fmt.Sprintf(`{"n":%d}`, seq))
		}
		events[i] = e.Seal(anchor)
		anchor = events[i].Anchor()
	}
	return events
}

func mustAppend(t *testing.T, s eventlog.Store, after eventlog.Anchor, events []eventlog.Event) {
	t.Helper()
	if err := s.Append(t.Context(), after, events); err != nil {
		t.Fatalf("append %d events after seq %d: %v", len(events), after.Seq, err)
	}
}

func mustRead(t *testing.T, s eventlog.Store, c eventlog.CustomerID, from uint64, limit int) []eventlog.Event {
	t.Helper()
	got, err := s.Read(t.Context(), c, from, limit)
	if err != nil {
		t.Fatalf("read %s from %d: %v", c, from, err)
	}
	return got
}

func wantEvents(t *testing.T, got, want []eventlog.Event) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("got %d events, want %d", len(got), len(want))
	}
	for i := range want {
		if !reflect.DeepEqual(got[i], want[i]) {
			t.Fatalf("event %d:\n got %+v\nwant %+v", i, got[i], want[i])
		}
	}
}

func wantHead(t *testing.T, s eventlog.Store, c eventlog.CustomerID, want eventlog.Anchor) {
	t.Helper()
	got, err := s.Head(t.Context(), c)
	if err != nil || got != want {
		t.Fatalf("head of %s: got %+v, %v; want %+v", c, got, err, want)
	}
}

func testEmptyStore(t *testing.T, s eventlog.Store) {
	wantHead(t, s, "acme", eventlog.Anchor{})
	wantEvents(t, mustRead(t, s, "acme", 1, 10), nil)
}

func testAppendAndRead(t *testing.T, s eventlog.Store) {
	events := Events("acme", eventlog.Anchor{}, 3)
	mustAppend(t, s, eventlog.Anchor{}, events)
	wantHead(t, s, "acme", events[2].Anchor())
	got := mustRead(t, s, "acme", 1, 10)
	wantEvents(t, got, events)
	if err := eventlog.VerifyChain(eventlog.Anchor{}, got); err != nil {
		t.Fatalf("events read back do not verify: %v", err)
	}
}

func testReadRanges(t *testing.T, s eventlog.Store) {
	events := Events("acme", eventlog.Anchor{}, 5)
	mustAppend(t, s, eventlog.Anchor{}, events)
	wantEvents(t, mustRead(t, s, "acme", 2, 2), events[1:3])
	wantEvents(t, mustRead(t, s, "acme", 4, 100), events[3:])
	wantEvents(t, mustRead(t, s, "acme", 6, 10), nil)
	wantEvents(t, mustRead(t, s, "acme", 0, 1), events[:1])
}

func testStaleAnchorConflicts(t *testing.T, s eventlog.Store) {
	first := Events("acme", eventlog.Anchor{}, 2)
	mustAppend(t, s, eventlog.Anchor{}, first)
	// Another writer still thinks the log is empty.
	err := s.Append(t.Context(), eventlog.Anchor{}, Events("acme", eventlog.Anchor{}, 1))
	if !errors.Is(err, eventlog.ErrConflict) {
		t.Fatalf("append after a stale anchor: got %v, want ErrConflict", err)
	}
	// The right sequence number with the wrong hash conflicts too.
	forged := eventlog.Anchor{Seq: 2, Hash: eventlog.Hash{7}}
	if err := s.Append(t.Context(), forged, Events("acme", forged, 1)); !errors.Is(err, eventlog.ErrConflict) {
		t.Fatalf("append after a forged anchor: got %v, want ErrConflict", err)
	}
	wantHead(t, s, "acme", first[1].Anchor())
}

func testBatchMustContinue(t *testing.T, s eventlog.Store) {
	events := Events("acme", eventlog.Anchor{}, 3)
	bad := map[string][]eventlog.Event{
		"empty batch":       nil,
		"gap":               {events[0], events[2]},
		"does not continue": events[1:],
	}
	mixed := Events("acme", eventlog.Anchor{}, 2)
	mixed[1].Customer = "globex"
	bad["two customers"] = mixed
	for name, batch := range bad {
		if err := s.Append(t.Context(), eventlog.Anchor{}, batch); err == nil {
			t.Errorf("%s: append succeeded, want an error", name)
		}
	}
	wantHead(t, s, "acme", eventlog.Anchor{})
}

func testBatchIsAllOrNothing(t *testing.T, s eventlog.Store) {
	events := Events("acme", eventlog.Anchor{}, 3)
	events[2].Seq = 9
	if err := s.Append(t.Context(), eventlog.Anchor{}, events); err == nil {
		t.Fatal("append of a broken batch succeeded")
	}
	wantHead(t, s, "acme", eventlog.Anchor{})
	wantEvents(t, mustRead(t, s, "acme", 1, 10), nil)
}

func testCustomersAreSeparate(t *testing.T, s eventlog.Store) {
	acme := Events("acme", eventlog.Anchor{}, 2)
	globex := Events("globex", eventlog.Anchor{}, 3)
	mustAppend(t, s, eventlog.Anchor{}, acme)
	mustAppend(t, s, eventlog.Anchor{}, globex)
	wantEvents(t, mustRead(t, s, "acme", 1, 10), acme)
	wantEvents(t, mustRead(t, s, "globex", 1, 10), globex)
	wantHead(t, s, "acme", acme[1].Anchor())
	wantHead(t, s, "initech", eventlog.Anchor{})
}

func testConcurrentAppendsRace(t *testing.T, s eventlog.Store) {
	const writers = 8
	var wg sync.WaitGroup
	errs := make(chan error, writers)
	for range writers {
		wg.Go(func() {
			errs <- s.Append(t.Context(), eventlog.Anchor{}, Events("acme", eventlog.Anchor{}, 2))
		})
	}
	wg.Wait()
	close(errs)
	won := 0
	for err := range errs {
		switch {
		case err == nil:
			won++
		case !errors.Is(err, eventlog.ErrConflict):
			t.Errorf("a losing writer got %v, want ErrConflict", err)
		}
	}
	if won != 1 {
		t.Fatalf("%d writers appended after the same anchor, want exactly 1", won)
	}
	if got := mustRead(t, s, "acme", 1, 10); len(got) != 2 {
		t.Fatalf("log holds %d events, want 2", len(got))
	}
}

func testWaitForNewEvents(t *testing.T, s eventlog.Store) {
	events := Events("acme", eventlog.Anchor{}, 2)
	mustAppend(t, s, eventlog.Anchor{}, events[:1])

	// An event after seq 0 is already there: no wait.
	if err := s.Wait(t.Context(), "acme", 0); err != nil {
		t.Fatalf("wait for an event already stored: %v", err)
	}
	// Nothing after seq 1 yet: a cancelled wait returns the context's error.
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := s.Wait(ctx, "acme", 1); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled wait: got %v, want context.Canceled", err)
	}
	// A waiter wakes when the event arrives, and not for another customer's.
	done := make(chan error, 1)
	go func() { done <- s.Wait(t.Context(), "acme", 1) }()
	mustAppend(t, s, eventlog.Anchor{}, Events("globex", eventlog.Anchor{}, 1))
	select {
	case err := <-done:
		t.Fatalf("wait returned %v before acme had a new event", err)
	default:
	}
	mustAppend(t, s, events[0].Anchor(), events[1:])
	if err := <-done; err != nil {
		t.Fatalf("wait: %v", err)
	}
}

// importer is s, whose stores all take in whole logs.
func importer(t *testing.T, s eventlog.Store) eventlog.Importer {
	t.Helper()
	i, ok := s.(eventlog.Importer)
	if !ok {
		t.Fatalf("%T is no eventlog.Importer", s)
	}
	return i
}

func testImportIsOneAppend(t *testing.T, s eventlog.Store) {
	events := Events("acme", eventlog.Anchor{}, 9)
	stop := errors.New("stop")
	for name, fill := range map[string]func(add func([]eventlog.Event) error) error{
		"stopped after two batches": func(add func([]eventlog.Event) error) error {
			return errors.Join(add(events[:4]), add(events[4:8]), stop)
		},
		"a gap": func(add func([]eventlog.Event) error) error {
			return errors.Join(add(events[:4]), add(events[5:]))
		},
		"another customer's batch": func(add func([]eventlog.Event) error) error {
			return add(Events("globex", eventlog.Anchor{}, 2))
		},
	} {
		if err := importer(t, s).Import(t.Context(), "acme", fill); err == nil || strings.HasPrefix(name, "stopped") != errors.Is(err, stop) {
			t.Errorf("%s: %v", name, err)
		}
		wantHead(t, s, "acme", eventlog.Anchor{})
		wantHead(t, s, "globex", eventlog.Anchor{})
	}
	done := make(chan error, 1)
	go func() { done <- s.Wait(t.Context(), "acme", 0) }()
	if err := importer(t, s).Import(t.Context(), "acme", func(add func([]eventlog.Event) error) error {
		batch := slices.Clone(events[:5]) // one slice for both batches
		if err := add(batch); err != nil {
			return err
		}
		return add(batch[:copy(batch, events[5:])])
	}); err != nil {
		t.Fatalf("import: %v", err)
	}
	wantEvents(t, mustRead(t, s, "acme", 1, 10), events)
	wantHead(t, s, "acme", events[8].Anchor())
	if err := <-done; err != nil {
		t.Errorf("wait for the import: %v", err)
	}
	mustAppend(t, s, events[8].Anchor(), Events("acme", events[8].Anchor(), 1))
}

func testImportOfAnEmptyLog(t *testing.T, s eventlog.Store) {
	mustAppend(t, s, eventlog.Anchor{}, Events("globex", eventlog.Anchor{}, 2))
	first := Events("acme", eventlog.Anchor{}, 1)
	mustAppend(t, s, eventlog.Anchor{}, first)
	err := importer(t, s).Import(t.Context(), "acme", func(func([]eventlog.Event) error) error {
		t.Error("fill was called for a log that has an event")
		return nil
	})
	if !errors.Is(err, eventlog.ErrConflict) {
		t.Errorf("import into a log with an event: got %v, want ErrConflict", err)
	}
	wantHead(t, s, "acme", first[0].Anchor())
}

func testImportHoldsTheLog(t *testing.T, s eventlog.Store) {
	events := Events("acme", eventlog.Anchor{}, 4)
	lost := make(chan error, 1)
	if err := importer(t, s).Import(t.Context(), "acme", func(add func([]eventlog.Event) error) error {
		if err := add(events[:2]); err != nil {
			return err
		}
		go func() { lost <- s.Append(t.Context(), eventlog.Anchor{}, Events("acme", eventlog.Anchor{}, 1)) }()
		select {
		case err := <-lost:
			lost <- err
			t.Errorf("an append returned %v during the import", err)
		case <-time.After(50 * time.Millisecond):
		}
		return add(events[2:])
	}); err != nil {
		t.Fatalf("import: %v", err)
	}
	if err := <-lost; !errors.Is(err, eventlog.ErrConflict) {
		t.Errorf("an append that waited for the import: got %v, want ErrConflict", err)
	}
	wantEvents(t, mustRead(t, s, "acme", 1, 10), events)
}
