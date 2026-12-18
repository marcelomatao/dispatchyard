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
