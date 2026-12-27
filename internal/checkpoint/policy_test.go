package checkpoint

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/store/memory"
)

// fakeClock is a clock the test moves by hand.
type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// sealedEvents returns n events for customer, sealed in a chain after prev.
func sealedEvents(customer eventlog.CustomerID, prev eventlog.Anchor, n int) []eventlog.Event {
	events := make([]eventlog.Event, n)
	for i := range events {
		e := eventlog.Event{
			ID: fmt.Sprintf("ev-%d", prev.Seq+1), Source: "test", Type: "test.event",
			Time: testTime, Customer: customer, Actor: "tester", SchemaVersion: 1,
			Data: []byte(fmt.Sprintf(`{"n":%d}`, prev.Seq+1)),
		}
		events[i] = e.Seal(prev)
		prev = events[i].Anchor()
	}
	return events
}

// appendEvents appends n new events to customer's log.
func appendEvents(t *testing.T, log eventlog.Store, customer eventlog.CustomerID, n int) {
	t.Helper()
	head, err := log.Head(t.Context(), customer)
	if err != nil {
		t.Fatal(err)
	}
	if err := log.Append(t.Context(), head, sealedEvents(customer, head, n)); err != nil {
		t.Fatalf("append %d events: %v", n, err)
	}
}

// sliceLog is an eventlog.Store over a slice the test may change at will,
// to model a log tampered with behind the broker's back.
type sliceLog struct {
	events []eventlog.Event
}

func (l *sliceLog) Append(context.Context, eventlog.Anchor, []eventlog.Event) error {
	return errors.New("sliceLog is read only")
}

func (l *sliceLog) Read(_ context.Context, c eventlog.CustomerID, from uint64, limit int) ([]eventlog.Event, error) {
	var out []eventlog.Event
	for _, e := range l.events {
		if e.Customer == c && e.Seq >= from && len(out) < limit {
			out = append(out, e)
		}
	}
	return out, nil
}

func (l *sliceLog) Head(_ context.Context, c eventlog.CustomerID) (eventlog.Anchor, error) {
	var head eventlog.Anchor
	for _, e := range l.events {
		if e.Customer == c {
			head = e.Anchor()
		}
	}
	return head, nil
}

func (l *sliceLog) Wait(context.Context, eventlog.CustomerID, uint64) error {
	return errors.New("sliceLog does not wait")
}

func TestPolicyDue(t *testing.T) {
	latest := rawCheckpoint(10)
	cases := []struct {
		name      string
		policy    Policy
		head      uint64
		hasLatest bool
		since     time.Duration
		want      bool
	}{
		{"empty log", Policy{Every: 5}, 0, false, 0, false},
		{"first event, no checkpoint yet", Policy{Every: 5}, 1, false, 0, true},
		{"one short of N", Policy{Every: 5}, 14, true, 0, false},
		{"N events", Policy{Every: 5}, 15, true, 0, true},
		{"over N events", Policy{Every: 5}, 40, true, 0, true},
		{"just before T", Policy{Interval: 10 * time.Minute}, 11, true, 10*time.Minute - time.Nanosecond, false},
		{"T after", Policy{Interval: 10 * time.Minute}, 11, true, 10 * time.Minute, true},
		{"T after but no new event", Policy{Interval: 10 * time.Minute}, 10, true, time.Hour, false},
		{"count off", Policy{Interval: time.Hour}, 1000, true, time.Minute, false},
		{"time off", Policy{Every: 5}, 11, true, 24 * time.Hour, false},
		{"either: count", Policy{Every: 5, Interval: time.Hour}, 15, true, time.Minute, true},
		{"either: time", Policy{Every: 5, Interval: time.Hour}, 11, true, time.Hour, true},
		{"neither", Policy{Every: 5, Interval: time.Hour}, 11, true, time.Minute, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := tc.policy.Due(eventlog.Anchor{Seq: tc.head}, latest, tc.hasLatest, latest.Time.Add(tc.since))
			if got != tc.want {
				t.Errorf("due = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestPolicyValidate(t *testing.T) {
	for _, p := range []Policy{{}, {Interval: -time.Second}, {Every: 3, Interval: -time.Second}} {
		if err := p.Validate(); !errors.Is(err, ErrInvalid) {
			t.Errorf("validate %+v: err = %v, want ErrInvalid", p, err)
		}
	}
	for _, p := range []Policy{{Every: 1}, {Interval: time.Minute}, {Every: 100, Interval: time.Hour}} {
		if err := p.Validate(); err != nil {
			t.Errorf("validate %+v: %v", p, err)
		}
	}
}

func newTestCheckpointer(t *testing.T, log eventlog.Store, store Store, s *Signer, p Policy, clk *fakeClock) *Checkpointer {
	t.Helper()
	c, err := NewCheckpointer(log, store, s, p, clk.Now)
	if err != nil {
		t.Fatalf("new checkpointer: %v", err)
	}
	return c
}

func TestCheckpointerTakesCheckpointsEveryNEventsAndAfterT(t *testing.T) {
	log, store := memory.New(), NewMemoryStore()
	s := newTestSigner(t, "broker-1")
	v := newTestVerifier(t, s)
	clk := &fakeClock{now: testTime}
	c := newTestCheckpointer(t, log, store, s, Policy{Every: 3, Interval: time.Hour}, clk)

	var taken []uint64
	tick := func() {
		t.Helper()
		cp, ok, err := c.Tick(t.Context(), acme)
		if err != nil {
			t.Fatalf("tick: %v", err)
		}
		if !ok {
			return
		}
		taken = append(taken, cp.Anchor.Seq)
		if !cp.Time.Equal(clk.Now()) {
			t.Errorf("checkpoint at seq %d has time %v, want the clock's %v", cp.Anchor.Seq, cp.Time, clk.Now())
		}
		if err := v.Verify(cp); err != nil {
			t.Errorf("checkpoint at seq %d does not verify: %v", cp.Anchor.Seq, err)
		}
		head, err := log.Head(t.Context(), acme)
		if err != nil || cp.Anchor != head {
			t.Errorf("checkpoint anchor %+v, want the log head %+v (%v)", cp.Anchor, head, err)
		}
	}

	tick() // empty log: nothing to sign
	for range 7 {
		appendEvents(t, log, acme, 1)
		clk.Advance(time.Minute)
		tick()
	}
	if want := []uint64{1, 4, 7}; fmt.Sprint(taken) != fmt.Sprint(want) {
		t.Fatalf("checkpoints at seqs %v, want %v", taken, want)
	}

	appendEvents(t, log, acme, 1)            // seq 8, one event past the latest checkpoint
	clk.Advance(time.Hour - time.Nanosecond) // just short of T since the checkpoint at seq 7
	tick()
	clk.Advance(time.Nanosecond)
	tick()
	tick() // nothing new since
	if want := []uint64{1, 4, 7, 8}; fmt.Sprint(taken) != fmt.Sprint(want) {
		t.Fatalf("checkpoints at seqs %v, want %v", taken, want)
	}

	list, err := store.List(t.Context(), acme)
	if err != nil || len(list) != len(taken) {
		t.Errorf("store holds %d checkpoints, %v; want %d", len(list), err, len(taken))
	}
}

func TestCheckpointerRefusesToSignABrokenChain(t *testing.T) {
	events := sealedEvents(acme, eventlog.Anchor{}, 5)
	log := &sliceLog{events: events[:3]}
	store := NewMemoryStore()
	clk := &fakeClock{now: testTime}
	c := newTestCheckpointer(t, log, store, newTestSigner(t, "broker-1"), Policy{Every: 2}, clk)
	if _, ok, err := c.Tick(t.Context(), acme); err != nil || !ok {
		t.Fatalf("first tick: ok = %v, err = %v", ok, err)
	}
	// Event 3, already checkpointed, is changed and the rest resealed after it.
	changed := events[2]
	changed.Actor = "intruder"
	changed = changed.Seal(events[1].Anchor())
	log.events = append([]eventlog.Event{events[0], events[1], changed}, sealedEvents(acme, changed.Anchor(), 2)...)
	_, ok, err := c.Tick(t.Context(), acme)
	if !errors.Is(err, eventlog.ErrBrokenChain) || ok {
		t.Fatalf("tick over a rewritten log: ok = %v, err = %v; want ErrBrokenChain", ok, err)
	}
	if list, _ := store.List(t.Context(), acme); len(list) != 1 {
		t.Errorf("store holds %d checkpoints, want only the first", len(list))
	}
}

// A log that ends before its latest checkpoint, as after a restore that lost
// events, is an error at every look, whether or not a checkpoint is due.
func TestCheckpointerSaysThatALogEndsEarly(t *testing.T) {
	events := sealedEvents(acme, eventlog.Anchor{}, 5)
	log := &sliceLog{events: events}
	clk := &fakeClock{now: testTime}
	c := newTestCheckpointer(t, log, NewMemoryStore(), newTestSigner(t, "broker-1"), Policy{Every: 100}, clk)
	if _, ok, err := c.Tick(t.Context(), acme); err != nil || !ok {
		t.Fatalf("first tick: ok = %v, err = %v", ok, err)
	}
	for _, left := range []int{4, 0} {
		log.events = events[:left]
		for name, take := range map[string]func(context.Context, eventlog.CustomerID) (Checkpoint, bool, error){"tick": c.Tick, "flush": c.Flush} {
			_, ok, err := take(t.Context(), acme)
			if ok {
				t.Errorf("%s with %d events left took a checkpoint", name, left)
			}
			wantCheckpointError(t, err, ErrTruncated, 5)
		}
	}
}

func TestNewCheckpointerRefusesABadPolicy(t *testing.T) {
	clk := &fakeClock{now: testTime}
	if _, err := NewCheckpointer(memory.New(), NewMemoryStore(), newTestSigner(t, "k"), Policy{}, clk.Now); !errors.Is(err, ErrInvalid) {
		t.Errorf("err = %v, want ErrInvalid", err)
	}
}
