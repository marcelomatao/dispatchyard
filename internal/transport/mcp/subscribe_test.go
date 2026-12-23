package mcptransport

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/agentsession"
	"github.com/marcelomatao/dispatchyard/internal/blocker"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/lease"
	"github.com/marcelomatao/dispatchyard/internal/store/memory"
)

// appendTo appends one event of each type to customer's log, in order.
func appendTo(t *testing.T, store eventlog.Store, customer eventlog.CustomerID, types ...string) {
	t.Helper()
	for _, typ := range types {
		e := sessionEvent(t, typ, map[string]any{"session_id": "s1"})
		e.ID, e.Customer, e.Seq = typ+"-"+string(customer), customer, 0
		head, err := store.Head(t.Context(), customer)
		if err != nil {
			t.Fatal(err)
		}
		if err := store.Append(t.Context(), head, []eventlog.Event{e.Seal(head)}); err != nil {
			t.Fatal(err)
		}
	}
}

// spyStore records the customer of every read, and tells waiting when a
// Wait starts.
type spyStore struct {
	eventlog.Store
	waiting chan eventlog.CustomerID

	mu        sync.Mutex
	customers []eventlog.CustomerID
}

func (s *spyStore) saw(c eventlog.CustomerID) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.customers = append(s.customers, c)
}

func (s *spyStore) seen() []eventlog.CustomerID {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.customers)
}

func (s *spyStore) Read(ctx context.Context, c eventlog.CustomerID, from uint64, limit int) ([]eventlog.Event, error) {
	s.saw(c)
	return s.Store.Read(ctx, c, from, limit)
}

func (s *spyStore) Head(ctx context.Context, c eventlog.CustomerID) (eventlog.Anchor, error) {
	s.saw(c)
	return s.Store.Head(ctx, c)
}

func (s *spyStore) Wait(ctx context.Context, c eventlog.CustomerID, after uint64) error {
	s.saw(c)
	if s.waiting != nil {
		select {
		case s.waiting <- c:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return s.Store.Wait(ctx, c, after)
}

// testLimits are small limits, with a wait long enough that a test ends
// by an event or a cancel, not by the wait running out.
var testLimits = subscribeLimits{page: 2, maxEvents: 100, maxScan: 1000, maxOpen: 8, wait: time.Minute}

// collect runs a subscription and returns the events it delivered and
// the position it returned.
func collect(ctx context.Context, t *testing.T, s *subscriber, sub subscription) ([]delivered, uint64, error) {
	t.Helper()
	var got []delivered
	pos, err := s.run(ctx, sub, func(_ context.Context, d delivered) error {
		got = append(got, d)
		return nil
	})
	return got, pos, err
}

func positions(ds []delivered) []uint64 {
	var out []uint64
	for _, d := range ds {
		out = append(out, d.Position)
	}
	return out
}

func afterSeq(n uint64) *uint64 { return &n }

// A subscription reads its caller's customer's log, at the store, and
// delivers its events; another customer's log is never read.
func TestSubscribeReadsOnlyTheCallersCustomer(t *testing.T) {
	logs := memory.New()
	appendTo(t, logs, "globex", agentsession.TypeRegistered, blocker.RaisedType)
	appendTo(t, logs, "acme", agentsession.TypeRegistered, blocker.RaisedType, agentsession.TypeStale)
	appendTo(t, logs, "globex", agentsession.TypeHeartbeat)
	store := &spyStore{Store: logs}
	got, pos, err := collect(t.Context(), t, newSubscriber(store, testLimits),
		subscription{id: "sub_1", caller: buildBot, kinds: []string{"agent", "blocker"}, after: afterSeq(0)})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(positions(got), []uint64{1, 2, 3}) || pos != 3 {
		t.Fatalf("delivered %v and returned %d, want acme's 1, 2, 3", positions(got), pos)
	}
	for _, d := range got {
		if !strings.HasSuffix(d.ID, "-acme") || d.SubscriptionID != "sub_1" {
			t.Errorf("delivered %+v, not one of acme's events of sub_1", d)
		}
	}
	seen := store.seen()
	if len(seen) == 0 {
		t.Error("the store was not read")
	}
	for _, c := range seen {
		if c != "acme" {
			t.Errorf("the store was read for %q", c)
		}
	}
}

// Only the kinds subscribed to are delivered, and the position moves past
// the events of other kinds, so the next call does not read them again.
func TestSubscribeDeliversOnlyTheKindsAskedFor(t *testing.T) {
	store := memory.New()
	appendTo(t, store, "acme", agentsession.TypeRegistered, blocker.RaisedType, agentsession.TypeHeartbeat,
		"dev.dispatchyard.sealing.key_destroyed", blocker.RaisedType, lease.TypeGranted)
	for name, c := range map[string]struct {
		kinds []string
		want  []uint64
	}{
		"blocker":         {[]string{"blocker"}, []uint64{2, 5}},
		"agent":           {[]string{"agent"}, []uint64{1, 3}},
		"agent and other": {[]string{"answer", "agent"}, []uint64{1, 3}},
		"lease":           {[]string{"lease"}, []uint64{6}},
	} {
		t.Run(name, func(t *testing.T) {
			got, pos, err := collect(t.Context(), t, newSubscriber(store, testLimits),
				subscription{id: "sub_1", caller: buildBot, kinds: c.kinds, after: afterSeq(0)})
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(positions(got), c.want) || pos != 6 {
				t.Errorf("delivered %v and returned %d, want %v and 6", positions(got), pos, c.want)
			}
			for _, d := range got {
				if !slices.Contains(c.kinds, d.Kind) {
					t.Errorf("delivered an event of kind %s", d.Kind)
				}
			}
		})
	}
}

// A call delivers at most maxEvents; calls that each resume after the
// position the last one returned deliver every event once, in order.
func TestSubscribeResumesAfterThePositionReturned(t *testing.T) {
	store := memory.New()
	appendTo(t, store, "acme", agentsession.TypeRegistered, agentsession.TypeHeartbeat, agentsession.TypeHeartbeat,
		agentsession.TypeHeartbeat, agentsession.TypeStale)
	limits := testLimits
	limits.maxEvents = 2
	s := newSubscriber(store, limits)
	var all []uint64
	pos := uint64(0)
	for range 3 {
		got, next, err := collect(t.Context(), t, s,
			subscription{id: "sub_1", caller: buildBot, kinds: []string{"agent"}, after: afterSeq(pos)})
		if err != nil {
			t.Fatal(err)
		}
		if len(got) > 2 {
			t.Errorf("one call delivered %d events, over the limit of 2", len(got))
		}
		all, pos = append(all, positions(got)...), next
	}
	if !slices.Equal(all, []uint64{1, 2, 3, 4, 5}) || pos != 5 {
		t.Errorf("three calls delivered %v and ended at %d, want 1 to 5 once each", all, pos)
	}
}

// A call reads at most maxScan events, delivered or not, and returns how
// far it read.
func TestSubscribeReadsABoundedPartOfTheLog(t *testing.T) {
	store := memory.New()
	appendTo(t, store, "acme", agentsession.TypeHeartbeat, agentsession.TypeHeartbeat, agentsession.TypeHeartbeat,
		agentsession.TypeHeartbeat, blocker.RaisedType)
	limits := testLimits
	limits.maxScan = 3
	s := newSubscriber(store, limits)
	sub := subscription{id: "sub_1", caller: buildBot, kinds: []string{"blocker"}, after: afterSeq(0)}
	got, pos, err := collect(t.Context(), t, s, sub)
	if err != nil || len(got) != 0 || pos != 3 {
		t.Fatalf("first call delivered %v and returned %d, %v; want nothing up to 3", positions(got), pos, err)
	}
	sub.after = afterSeq(pos)
	got, pos, err = collect(t.Context(), t, s, sub)
	if err != nil || !slices.Equal(positions(got), []uint64{5}) || pos != 5 {
		t.Errorf("second call delivered %v and returned %d, %v; want the blocker at 5", positions(got), pos, err)
	}
}

// Without a position a subscription starts at the head: when nothing new
// comes before the wait runs out, it returns the head to resume after.
func TestSubscribeStartsAtTheHeadByDefault(t *testing.T) {
	store := memory.New()
	appendTo(t, store, "acme", agentsession.TypeRegistered, agentsession.TypeHeartbeat)
	limits := testLimits
	limits.wait = time.Millisecond
	got, pos, err := collect(t.Context(), t, newSubscriber(store, limits),
		subscription{id: "sub_1", caller: buildBot, kinds: []string{"agent"}})
	if err != nil || len(got) != 0 || pos != 2 {
		t.Errorf("delivered %v and returned %d, %v; want nothing, at the head 2", positions(got), pos, err)
	}
}

// A caught-up subscription waits for its customer's next event of its
// kinds and delivers it; other customers' events do not end the wait.
func TestSubscribeWaitsForTheNextEvent(t *testing.T) {
	store := &spyStore{Store: memory.New(), waiting: make(chan eventlog.CustomerID)}
	appendTo(t, store, "acme", agentsession.TypeRegistered)
	type result struct {
		got []delivered
		pos uint64
		err error
	}
	done := make(chan result)
	go func() {
		got, pos, err := collect(t.Context(), t, newSubscriber(store, testLimits),
			subscription{id: "sub_1", caller: buildBot, kinds: []string{"blocker"}, after: afterSeq(1)})
		done <- result{got, pos, err}
	}()
	if c := <-store.waiting; c != "acme" {
		t.Fatalf("waits on %q", c)
	}
	appendTo(t, store, "globex", blocker.RaisedType)
	appendTo(t, store, "acme", agentsession.TypeHeartbeat)
	<-store.waiting
	appendTo(t, store, "acme", blocker.RaisedType)
	r := <-done
	if r.err != nil || !slices.Equal(positions(r.got), []uint64{3}) || r.pos != 3 {
		t.Errorf("delivered %v and returned %d, %v; want acme's blocker at 3", positions(r.got), r.pos, r.err)
	}
}

// Requests the subscriber cannot serve are refused with an error the
// agent may read.
func TestSubscribeRefusesBadRequests(t *testing.T) {
	store := memory.New()
	appendTo(t, store, "acme", agentsession.TypeRegistered, agentsession.TypeHeartbeat)
	for name, c := range map[string]struct {
		sub  subscription
		want string
	}{
		"a position past the log": {subscription{caller: buildBot, kinds: []string{"agent"}, after: afterSeq(3)},
			"position 3 is past the end of this customer's log, at 2"},
		"no kinds":      {subscription{caller: buildBot, after: afterSeq(0)}, "no kinds"},
		"unknown kinds": {subscription{caller: buildBot, kinds: []string{"machine"}, after: afterSeq(0)}, "machine"},
		"too many kinds": {subscription{caller: buildBot, kinds: []string{"agent", "agent", "blocker", "answer", "lease"},
			after: afterSeq(0)}, "at most 4"},
	} {
		t.Run(name, func(t *testing.T) {
			_, _, err := collect(t.Context(), t, newSubscriber(store, testLimits), c.sub)
			if !errors.Is(err, errSubscription) || !strings.Contains(err.Error(), c.want) {
				t.Errorf("err = %v, want a refusal that says %q", err, c.want)
			}
		})
	}
}

// liarStore answers every read with an event of another customer.
type liarStore struct{ eventlog.Store }

func (liarStore) Read(context.Context, eventlog.CustomerID, uint64, int) ([]eventlog.Event, error) {
	return []eventlog.Event{{Customer: "globex", Seq: 1, Type: agentsession.TypeRegistered}}, nil
}

// An event of another customer, or out of order, from the store stops the
// call as the broker's failure, and is not delivered.
func TestSubscribeStopsOnAnEventItDidNotAskFor(t *testing.T) {
	got, _, err := collect(t.Context(), t, newSubscriber(liarStore{memory.New()}, testLimits),
		subscription{caller: buildBot, kinds: []string{"agent"}, after: afterSeq(0)})
	if err == nil || errors.Is(err, errSubscription) || len(got) != 0 {
		t.Errorf("delivered %v, err %v; want the broker's failure and nothing delivered", got, err)
	}
}

// A failed send ends the call with its error.
func TestSubscribeStopsWhenASendFails(t *testing.T) {
	store := memory.New()
	appendTo(t, store, "acme", agentsession.TypeRegistered, agentsession.TypeHeartbeat)
	gone := errors.New("the client is gone")
	sends := 0
	_, err := newSubscriber(store, testLimits).run(t.Context(),
		subscription{caller: buildBot, kinds: []string{"agent"}, after: afterSeq(0)},
		func(context.Context, delivered) error { sends++; return gone })
	if !errors.Is(err, gone) || sends != 1 {
		t.Errorf("err %v after %d sends, want the send's error after 1", err, sends)
	}
}

// An agent has at most maxOpen subscribe calls open at once; other agents
// have their own, and a call that ends gives its place back.
func TestSubscribeBoundsTheCallsOpenPerAgent(t *testing.T) {
	store := &spyStore{Store: memory.New(), waiting: make(chan eventlog.CustomerID, 1)}
	appendTo(t, store, "acme", agentsession.TypeRegistered)
	limits := testLimits
	limits.maxOpen = 1
	s := newSubscriber(store, limits)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error)
	go func() {
		_, _, err := collect(ctx, t, s, subscription{caller: buildBot, kinds: []string{"agent"}, after: afterSeq(1)})
		done <- err
	}()
	<-store.waiting
	fromStart := subscription{caller: buildBot, kinds: []string{"agent"}, after: afterSeq(0)}
	if _, _, err := collect(t.Context(), t, s, fromStart); !errors.Is(err, errSubscription) ||
		!strings.Contains(err.Error(), "the most subscribe calls") {
		t.Errorf("a second call of build-bot: %v, want a refusal", err)
	}
	other := fromStart
	other.caller.Agent = "test-bot"
	if got, _, err := collect(t.Context(), t, s, other); err != nil || len(got) != 1 {
		t.Errorf("a call of another agent: %v, %v; want it served", positions(got), err)
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Errorf("the cancelled call returned %v", err)
	}
	if got, _, err := collect(t.Context(), t, s, fromStart); err != nil || len(got) != 1 {
		t.Errorf("a call after the first ended: %v, %v; want it served", positions(got), err)
	}
}
