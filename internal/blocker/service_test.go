package blocker_test

import (
	"errors"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/agentsession"
	"github.com/marcelomatao/dispatchyard/internal/blocker"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/sealing"
	"github.com/marcelomatao/dispatchyard/internal/store/memory"
)

// The keyring is what the broker seals and opens blockers with.
var _ blocker.Keys = (*sealing.Keyring)(nil)

// fakeClock is a clock that moves only when the test moves it.
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// broker is a blocker service and the agent sessions on one log.
type broker struct {
	store    *memory.Store
	keys     *sealing.Keyring
	clock    *fakeClock
	sessions *agentsession.Service
	blockers *blocker.Service
}

func newBroker(t *testing.T) *broker {
	t.Helper()
	b := &broker{store: memory.New(), keys: newKeyring(t), clock: &fakeClock{t: now}}
	b.sessions = agentsession.New(b.store, agentsession.Options{
		Clock: b.clock.Now, HeartbeatEvery: 30 * time.Second, MissedBeats: 3,
	})
	b.blockers = blocker.NewService(b.store, b.keys, blocker.Options{Clock: b.clock.Now})
	return b
}

func (b *broker) register(t *testing.T, c blocker.Caller) string {
	t.Helper()
	s, err := b.sessions.Register(t.Context(), agentsession.Agent{Customer: c.Customer, Name: c.Agent}, "")
	if err != nil {
		t.Fatal(err)
	}
	return s.ID
}

// events returns customer c's log.
func (b *broker) events(t *testing.T, c eventlog.CustomerID) []eventlog.Event {
	t.Helper()
	events, err := b.store.Read(t.Context(), c, 1, 1000)
	if err != nil {
		t.Fatal(err)
	}
	return events
}

// raised returns customer c's raised events.
func (b *broker) raised(t *testing.T, c eventlog.CustomerID) []eventlog.Event {
	t.Helper()
	var out []eventlog.Event
	for _, e := range b.events(t, c) {
		if e.Type == blocker.RaisedType {
			out = append(out, e)
		}
	}
	return out
}

// sessionInput is the usual input, in session id, with its evidence seen
// a minute before the clock.
func sessionInput(b *broker, id string) blocker.Input {
	inp := input()
	inp.SessionID = id
	for i := range inp.Evidence {
		inp.Evidence[i].SeenAt = b.clock.Now().Add(-time.Minute).Format(time.RFC3339)
	}
	inp.Deadline = ptr(b.clock.Now().Add(2 * time.Hour).Format(time.RFC3339))
	return inp
}

func TestServiceRaiseRecordsTheBlockerInTheCallersLog(t *testing.T) {
	b := newBroker(t)
	id := b.register(t, caller)
	got, err := b.blockers.Raise(t.Context(), caller, sessionInput(b, id))
	if err != nil {
		t.Fatal(err)
	}
	if got.Duplicate || got.ID == "" {
		t.Fatalf("Raise = %+v", got)
	}
	events := b.raised(t, alice)
	if len(events) != 1 || events[0].Subject != got.ID || events[0].Actor != "agent:builder-1" {
		t.Fatalf("alice's raised events: %+v", events)
	}
	back, err := blocker.Open(t.Context(), b.keys, alice, events[0])
	if err != nil {
		t.Fatal(err)
	}
	if back.ID != got.ID || back.SessionID != id || back.Question != input().Question ||
		!reflect.DeepEqual(back.Options, input().Options) {
		t.Errorf("read back %+v", back)
	}
	if n := len(b.events(t, bob)); n != 0 {
		t.Errorf("bob's log has %d events", n)
	}
}

// A session that is not a live one of the caller's agent is refused, and
// nothing is recorded.
func TestServiceRaiseRefusesASessionThatIsNotTheCallers(t *testing.T) {
	b := newBroker(t)
	own := b.register(t, caller)
	otherAgent := b.register(t, blocker.Caller{Agent: "builder-2", Customer: alice})
	otherCustomer := b.register(t, blocker.Caller{Agent: "builder-1", Customer: bob})
	cases := []struct {
		name    string
		session string
		want    error
	}{
		{"an unknown session", "nope", blocker.ErrNoSession},
		{"another agent's session", otherAgent, blocker.ErrNoSession},
		{"a session of the same agent name in another customer", otherCustomer, blocker.ErrNoSession},
		{"an invalid input", "", blocker.ErrInvalid},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			before := len(b.events(t, alice))
			_, err := b.blockers.Raise(t.Context(), caller, sessionInput(b, tc.session))
			if !errors.Is(err, tc.want) {
				t.Errorf("err = %v, want %v", err, tc.want)
			}
			if after := len(b.events(t, alice)); after != before {
				t.Errorf("the log grew from %d to %d events", before, after)
			}
		})
	}
	if _, err := b.blockers.Raise(t.Context(), caller, sessionInput(b, own)); err != nil {
		t.Errorf("the caller's own session after the refusals: %v", err)
	}
}

// A session past its heartbeat deadline, marked stale or not yet, is
// refused until a heartbeat brings it back.
func TestServiceRaiseRefusesAStaleSession(t *testing.T) {
	b := newBroker(t)
	id := b.register(t, caller)
	b.clock.Advance(90 * time.Second) // three missed heartbeats of 30 seconds
	if _, err := b.blockers.Raise(t.Context(), caller, sessionInput(b, id)); !errors.Is(err, blocker.ErrStaleSession) {
		t.Fatalf("at the deadline: err = %v, want ErrStaleSession", err)
	}
	sweeper := agentsession.NewSweeper(b.store, agentsession.SweeperOptions{
		Clock: b.clock.Now, Customers: []eventlog.CustomerID{alice},
	})
	if n, err := sweeper.Sweep(t.Context()); err != nil || n != 1 {
		t.Fatalf("sweep = %d, %v", n, err)
	}
	if _, err := b.blockers.Raise(t.Context(), caller, sessionInput(b, id)); !errors.Is(err, blocker.ErrStaleSession) {
		t.Fatalf("marked stale: err = %v, want ErrStaleSession", err)
	}
	if n := len(b.raised(t, alice)); n != 0 {
		t.Fatalf("%d blockers recorded from a stale session", n)
	}
	if _, err := b.sessions.Heartbeat(t.Context(), agentsession.Agent{Customer: alice, Name: "builder-1"}, id, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := b.blockers.Raise(t.Context(), caller, sessionInput(b, id)); err != nil {
		t.Errorf("after a heartbeat: %v", err)
	}
}

// Two brokers on one log each record their own blockers, in one chain.
func TestServiceRaiseOnTwoBrokersSharingALog(t *testing.T) {
	b := newBroker(t)
	other := blocker.NewService(b.store, b.keys, blocker.Options{Clock: b.clock.Now})
	id := b.register(t, caller)
	first := sessionInput(b, id)
	second := sessionInput(b, id)
	second.Question = "Another question?"
	if _, err := b.blockers.Raise(t.Context(), caller, first); err != nil {
		t.Fatal(err)
	}
	if _, err := other.Raise(t.Context(), caller, second); err != nil {
		t.Fatal(err)
	}
	if n := len(b.raised(t, alice)); n != 2 {
		t.Errorf("%d blockers recorded, want 2", n)
	}
	if err := eventlog.VerifyChain(eventlog.Anchor{}, b.events(t, alice)); err != nil {
		t.Errorf("the chain: %v", err)
	}
}

func agentOf(c blocker.Caller) agentsession.Agent {
	return agentsession.Agent{Customer: c.Customer, Name: c.Agent}
}
