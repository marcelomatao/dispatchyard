package lease

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/store/memory"
)

// How a step went is recorded once, while its lease is held or after, by its
// own agent or the runner on its machine, and only if it started. The step
// ended when the first event said so.
func TestOutcome(t *testing.T) {
	store, clock := memory.New(), &testClock{now: t0}
	svc := NewService(store, Options{Clock: clock.Now})
	h, other := session(t, store, clock, "build-bot"), session(t, store, clock, "other-bot")
	begin := func() string {
		t.Helper()
		l, err := svc.Request(t.Context(), h, testStep(), Amounts{})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := svc.Grant(t.Context(), acme, l.ID, "builder-1", ""); err != nil {
			t.Fatal(err)
		}
		return l.ID
	}
	id := begin()
	if _, err := svc.Outcome(t.Context(), h, id, Succeeded); !errors.Is(err, ErrMove) {
		t.Errorf("an outcome of a step that never started: %v", err)
	}
	if _, err := svc.Start(t.Context(), acme, "machine:builder-1", id); err != nil {
		t.Fatal(err)
	}
	clock.Advance(time.Minute)
	if _, err := svc.Outcome(t.Context(), other, id, Succeeded); !errors.Is(err, ErrNoLease) {
		t.Errorf("another agent's outcome: %v", err)
	}
	if err := svc.OutcomeOn(t.Context(), acme, "ssh", "builder-2", id, Failed); !errors.Is(err, ErrNoLease) {
		t.Errorf("another machine's outcome: %v", err)
	}
	if _, err := svc.Outcome(t.Context(), h, id, "maybe"); !errors.Is(err, ErrInvalid) {
		t.Errorf("an unknown outcome: %v", err)
	}
	if err := svc.OutcomeOn(t.Context(), acme, "ssh", "builder-1", id, Failed); err != nil {
		t.Fatal(err)
	}
	clock.Advance(time.Minute)
	if _, err := svc.Outcome(t.Context(), h, id, Succeeded); !errors.Is(err, ErrMove) {
		t.Errorf("the agent changed the runner's outcome: %v", err)
	}
	l, err := svc.Release(t.Context(), h, id, Amounts{}, Change{})
	if err != nil || l.Outcome != Failed || l.EndedAt.Sub(l.StartedAt) != time.Minute || !l.EndSeenAt.Equal(l.EndedAt) {
		t.Errorf("the lease: %+v, %v; want failed after a minute", l, err)
	}

	late := begin()
	if _, err := svc.Start(t.Context(), acme, "machine:builder-1", late); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Release(t.Context(), h, late, Amounts{}, Change{}); err != nil {
		t.Fatal(err)
	}
	if l, err := svc.Outcome(t.Context(), h, late, Succeeded); err != nil || l.Outcome != Succeeded || l.State != Released || !l.EndSeenAt.IsZero() {
		t.Errorf("an outcome told after the release: %+v, %v; want nobody to have seen the end", l, err)
	}
	clock.Advance(time.Minute)
	if err := svc.Measured(t.Context(), acme, "builder-1", late, gib); err != nil {
		t.Fatal(err)
	}
	if err := svc.Read(t.Context(), acme, func(v *View) {
		if l, _ := v.Lease(late); l.EndSeenAt.Sub(l.EndedAt) != time.Minute {
			t.Errorf("measured a minute after the release: %+v", l)
		}
	}); err != nil {
		t.Fatal(err)
	}
}

// A runner's outcome takes the place of the one its agent gave before it,
// once, and the step ended when the runner said so. A second outcome of
// either is refused, by the service and by the view.
func TestARunnersOutcomeReplacesItsAgents(t *testing.T) {
	store, clock := memory.New(), &testClock{now: t0}
	svc := NewService(store, Options{Clock: clock.Now})
	h := session(t, store, clock, "build-bot")
	l, err := svc.Request(t.Context(), h, testStep(), Amounts{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Grant(t.Context(), acme, l.ID, "builder-1", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Start(t.Context(), acme, "runner:ssh", l.ID); err != nil {
		t.Fatal(err)
	}
	clock.Advance(time.Minute)
	if l, err = svc.Outcome(t.Context(), h, l.ID, Succeeded); err != nil || l.OutcomeBy != "agent:build-bot" {
		t.Fatalf("the agent's outcome: %+v, %v", l, err)
	}
	if _, err := svc.Outcome(t.Context(), h, l.ID, Failed); !errors.Is(err, ErrMove) {
		t.Errorf("the agent's second outcome: %v, want ErrMove", err)
	}
	clock.Advance(time.Minute)
	if err := svc.OutcomeOn(t.Context(), acme, "ssh", "builder-1", l.ID, Failed); err != nil {
		t.Fatalf("the runner's outcome: %v", err)
	}
	if err := svc.OutcomeOn(t.Context(), acme, "ssh", "builder-1", l.ID, Succeeded); !errors.Is(err, ErrMove) {
		t.Errorf("the runner's second outcome: %v, want ErrMove", err)
	}
	if err := svc.Read(t.Context(), acme, func(v *View) {
		l, _ = v.Lease(l.ID)
		for _, actor := range []string{"agent:build-bot", "runner:ssh"} {
			if err := v.Apply(outcomeOf(acme, actor, l.ID, Succeeded, clock.Now())); err == nil {
				t.Errorf("the view took a second outcome by %s", actor)
			}
		}
	}); err != nil {
		t.Fatal(err)
	}
	if l.Outcome != Failed || l.OutcomeBy != "runner:ssh" || l.EndedAt.Sub(l.StartedAt) != 2*time.Minute {
		t.Errorf("the lease: %+v; want failed, by the runner, after two minutes", l)
	}
}

// What a model call is for goes with no other kind of step, and holds to
// its format.
func TestWhatACallIsFor(t *testing.T) {
	store, clock := memory.New(), &testClock{now: t0}
	svc := NewService(store, Options{Clock: clock.Now})
	h := session(t, store, clock, "build-bot")
	call := Step{Kind: "model_call", Repo: "r", Command: "c", TaskClass: "code-review", Level: "B", CanWait: true}
	if l, err := svc.Request(t.Context(), h, call, Amounts{}); err != nil || l.Step != call {
		t.Errorf("a call: %+v, %v", l, err)
	}
	for name, edit := range map[string]func(*Step){
		"a test with a class":     func(s *Step) { s.Kind, s.Level, s.CanWait = "test", "", false },
		"a test that can wait":    func(s *Step) { s.Kind, s.TaskClass, s.Level = "test", "", "" },
		"a class with a capital":  func(s *Step) { s.TaskClass = "Code" },
		"a class of two hyphens":  func(s *Step) { s.TaskClass = "a--b" },
		"a long class":            func(s *Step) { s.TaskClass = strings.Repeat("a", 65) },
		"an unknown level":        func(s *Step) { s.Level = "E" },
		"a level without a class": func(s *Step) { s.TaskClass = "" },
	} {
		s := call
		edit(&s)
		if _, err := svc.Request(t.Context(), h, s, Amounts{}); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v, want ErrInvalid", name, err)
		}
	}
}
