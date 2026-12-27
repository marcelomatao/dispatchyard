package agentsession

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/store/memory"
)

// fakeClock is a clock that moves only when the test moves it.
type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func newFakeClock() *fakeClock { return &fakeClock{now: t0} }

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

func newService(t *testing.T, store eventlog.Store, clock *fakeClock) *Service {
	t.Helper()
	return New(store, Options{Clock: clock.Now, HeartbeatEvery: 10 * time.Second, MissedBeats: 3})
}

// logTypes returns the types of the customer's events, in order.
func logTypes(t *testing.T, store eventlog.Store, c eventlog.CustomerID) []string {
	t.Helper()
	events, err := store.Read(t.Context(), c, 1, 1000)
	if err != nil {
		t.Fatal(err)
	}
	if err := eventlog.VerifyChain(eventlog.Anchor{}, events); err != nil {
		t.Fatalf("the log's chain is broken: %v", err)
	}
	var out []string
	for _, e := range events {
		out = append(out, strings.TrimPrefix(e.Type, "dev.dispatchyard.agent.session."))
	}
	return out
}

// Register starts a session in the log and says when it goes stale:
// after the missed heartbeats.
func TestRegisterStartsASessionInTheLog(t *testing.T) {
	store, clock := memory.New(), newFakeClock()
	s := newService(t, store, clock)
	got, err := s.Register(t.Context(), buildBot(), "release 1.2")
	if err != nil {
		t.Fatalf("Register: %v", err)
	}
	if got.ID == "" || got.Agent != "build-bot" || got.Owner != "ops" || got.Label != "release 1.2" ||
		got.HeartbeatEvery != 10*time.Second || got.RegisteredAt != t0 || got.StaleAt != t0.Add(30*time.Second) {
		t.Errorf("session %+v", got)
	}
	if types := logTypes(t, store, acme); len(types) != 1 || types[0] != "registered" {
		t.Errorf("log %v, want one registration", types)
	}
	var inView Session
	if err := s.Read(t.Context(), acme, func(v *View) { inView, _ = v.Session(got.ID) }); err != nil {
		t.Fatal(err)
	}
	if inView != got {
		t.Errorf("the view holds %+v, Register returned %+v", inView, got)
	}

	// Registering again starts another session: the earlier one goes stale
	// on its own if its agent is gone.
	again, err := s.Register(t.Context(), buildBot(), "release 1.2")
	if err != nil {
		t.Fatal(err)
	}
	if again.ID == got.ID {
		t.Error("a second registration got the same session id")
	}
}

// Each heartbeat is an event and moves the deadline on from its own time.
func TestHeartbeatKeepsTheSessionAlive(t *testing.T) {
	store, clock := memory.New(), newFakeClock()
	s := newService(t, store, clock)
	reg, err := s.Register(t.Context(), buildBot(), "")
	if err != nil {
		t.Fatal(err)
	}
	clock.Advance(25 * time.Second)
	got, err := s.Heartbeat(t.Context(), buildBot(), reg.ID, "running tests")
	if err != nil {
		t.Fatalf("Heartbeat: %v", err)
	}
	if got.StaleAt != t0.Add(55*time.Second) || got.LastSeen != t0.Add(25*time.Second) || got.Doing != "running tests" {
		t.Errorf("after the heartbeat %+v", got)
	}
	if types := logTypes(t, store, acme); len(types) != 2 || types[1] != "heartbeat" {
		t.Errorf("log %v, want a registration and a heartbeat", types)
	}
}

// A heartbeat for a session that is not the caller's own is refused the
// same way as one for a session that does not exist, so it tells nothing
// about other agents' sessions; nothing is written.
func TestHeartbeatRefusesSessionsThatAreNotTheCallers(t *testing.T) {
	store, clock := memory.New(), newFakeClock()
	s := newService(t, store, clock)
	reg, err := s.Register(t.Context(), buildBot(), "")
	if err != nil {
		t.Fatal(err)
	}
	tests := map[string]struct {
		who Agent
		id  string
	}{
		"no such session":            {buildBot(), "nope"},
		"another agent's session":    {Agent{Customer: acme, Name: "docs-bot", Owner: "ops"}, reg.ID},
		"another customer's session": {Agent{Customer: "globex", Name: "build-bot", Owner: "ops"}, reg.ID},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			if _, err := s.Heartbeat(t.Context(), tc.who, tc.id, ""); !errors.Is(err, ErrNoSession) {
				t.Errorf("Heartbeat: %v, want ErrNoSession", err)
			}
		})
	}
	if types := logTypes(t, store, acme); len(types) != 1 {
		t.Errorf("log %v, want the registration alone", types)
	}
	if types := logTypes(t, store, "globex"); len(types) != 0 {
		t.Errorf("globex's log %v, want none", types)
	}
}

// What the caller is and says is checked before anything is written.
func TestServiceRefusesBadInput(t *testing.T) {
	s := newService(t, memory.New(), newFakeClock())
	tests := map[string]func() error{
		"no customer": func() error {
			_, err := s.Register(t.Context(), Agent{Name: "a"}, "")
			return err
		},
		"no agent name": func() error {
			_, err := s.Register(t.Context(), Agent{Customer: acme}, "")
			return err
		},
		"a label too long": func() error {
			_, err := s.Register(t.Context(), buildBot(), strings.Repeat("é", MaxLabel+1))
			return err
		},
		"doing too long": func() error {
			_, err := s.Heartbeat(t.Context(), buildBot(), "s1", strings.Repeat("x", MaxDoing+1))
			return err
		},
	}
	for name, call := range tests {
		t.Run(name, func(t *testing.T) {
			if err := call(); !errors.Is(err, ErrInvalid) {
				t.Errorf("%v, want ErrInvalid", err)
			}
		})
	}
}

// A call whose context ends while it reads the log fails, and the next
// call still works: a cancelled caller does not break the customer's view.
func TestACancelledCallDoesNotBreakTheNextOne(t *testing.T) {
	store, clock := ctxStore{memory.New()}, newFakeClock()
	s := newService(t, store, clock)
	if _, err := s.Register(t.Context(), buildBot(), ""); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := s.Register(ctx, buildBot(), ""); err == nil {
		t.Fatal("Register with a cancelled context succeeded")
	}
	if _, err := s.Register(t.Context(), buildBot(), ""); err != nil {
		t.Fatalf("Register after a cancelled call: %v", err)
	}
}

// ctxStore is a store whose reads fail once their context ends, as the
// SQLite and Postgres stores' do.
type ctxStore struct{ eventlog.Store }

func (s ctxStore) Read(ctx context.Context, c eventlog.CustomerID, from uint64, limit int) ([]eventlog.Event, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return s.Store.Read(ctx, c, from, limit)
}

// The defaults: a heartbeat every 30 seconds, stale after three missed.
func TestServiceDefaults(t *testing.T) {
	clock := newFakeClock()
	s := New(memory.New(), Options{Clock: clock.Now})
	got, err := s.Register(t.Context(), buildBot(), "")
	if err != nil {
		t.Fatal(err)
	}
	if got.HeartbeatEvery != DefaultHeartbeatEvery || got.StaleAt != t0.Add(3*DefaultHeartbeatEvery) {
		t.Errorf("session %+v", got)
	}
	if DefaultHeartbeatEvery != 30*time.Second {
		t.Errorf("DefaultHeartbeatEvery %v", DefaultHeartbeatEvery)
	}
}

// readsStore counts the reads that start at the log's first event: a
// rebuild of the view.
type readsStore struct {
	eventlog.Store
	mu       sync.Mutex
	rebuilds int
}

func (s *readsStore) Read(ctx context.Context, c eventlog.CustomerID, from uint64, limit int) ([]eventlog.Event, error) {
	if from == 1 {
		s.mu.Lock()
		s.rebuilds++
		s.mu.Unlock()
	}
	return s.Store.Read(ctx, c, from, limit)
}

// A refused heartbeat keeps the customer's view: refusals cost no rebuild
// of the view from the whole log.
func TestARefusalKeepsTheView(t *testing.T) {
	store := &readsStore{Store: memory.New()}
	s := newService(t, store, newFakeClock())
	reg, err := s.Register(t.Context(), buildBot(), "")
	if err != nil {
		t.Fatal(err)
	}
	store.rebuilds = 0
	for range 3 {
		if _, err := s.Heartbeat(t.Context(), buildBot(), "nope", ""); !errors.Is(err, ErrNoSession) {
			t.Fatalf("Heartbeat: %v", err)
		}
	}
	if _, err := s.Heartbeat(t.Context(), buildBot(), reg.ID, ""); err != nil {
		t.Fatal(err)
	}
	if store.rebuilds != 0 {
		t.Errorf("the view was rebuilt from the log's start %d times, want none", store.rebuilds)
	}
}

// A session registered with a prefix has an id that starts with it, another
// each time, and is a session like any other.
func TestRegisterAsStartsTheIdWithItsPrefix(t *testing.T) {
	store, clock := memory.New(), newFakeClock()
	s := newService(t, store, clock)
	a := Agent{Customer: "acme", Name: "planner", Owner: "a2a"}
	first, err := s.RegisterAs(t.Context(), a, "question-1_a-", "")
	if err != nil {
		t.Fatal(err)
	}
	second, err := s.RegisterAs(t.Context(), a, "question-1_a-", "")
	if err != nil || first.ID == second.ID || !strings.HasPrefix(first.ID, "question-1_a-") || !strings.HasPrefix(second.ID, "question-1_a-") {
		t.Errorf("the ids are %q and %q, %v", first.ID, second.ID, err)
	}
	if _, err := s.Heartbeat(t.Context(), a, first.ID, "waits"); err != nil {
		t.Errorf("heartbeat: %v", err)
	}
	for _, bad := range []string{"a b", "é", "a/", strings.Repeat("a", 101)} {
		if _, err := s.RegisterAs(t.Context(), a, bad, ""); !errors.Is(err, ErrInvalid) {
			t.Errorf("prefix %.10q: %v, want ErrInvalid", bad, err)
		}
	}
}
