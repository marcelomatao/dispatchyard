package blocker_test

import (
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/blocker"
)

// Evidence older than the bound is refused before anything is recorded,
// with a message that asks the agent to recheck its last step; the same
// blocker raised again with fresh evidence is recorded.
func TestServiceRaiseRefusesStaleEvidence(t *testing.T) {
	b := newBroker(t)
	id := b.register(t, caller)
	inp := sessionInput(b, id)
	inp.Evidence[1].SeenAt = b.clock.Now().Add(-blocker.DefaultMaxEvidenceAge - time.Second).Format(time.RFC3339)
	_, err := b.blockers.Raise(t.Context(), caller, inp)
	if !errors.Is(err, blocker.ErrStaleEvidence) {
		t.Fatalf("err = %v, want ErrStaleEvidence", err)
	}
	if !strings.Contains(err.Error(), "evidence[1]") || !strings.Contains(err.Error(), "recheck your last step") {
		t.Errorf("message %q does not name the evidence or ask for a recheck", err)
	}
	if n := len(b.raised(t, alice)); n != 0 {
		t.Fatalf("%d blockers recorded with stale evidence", n)
	}
	if _, err := b.blockers.Raise(t.Context(), caller, sessionInput(b, id)); err != nil {
		t.Errorf("raised again with fresh evidence: %v", err)
	}
}

// The bound comes from the options.
func TestServiceRaiseTakesItsChecksFromTheOptions(t *testing.T) {
	b := newBroker(t)
	strict := blocker.NewService(b.store, b.keys, blocker.Options{
		Clock: b.clock.Now, Checks: blocker.Checks{MaxEvidenceAge: 30 * time.Second},
	})
	id := b.register(t, caller)
	if _, err := strict.Raise(t.Context(), caller, sessionInput(b, id)); !errors.Is(err, blocker.ErrStaleEvidence) {
		t.Errorf("evidence a minute old with a 30 second bound: err = %v, want ErrStaleEvidence", err)
	}
}

// An open blocker whose text was removed repeats nothing, and keeps its agent
// from raising nothing.
func TestServiceRaisesBesideARemovedBlocker(t *testing.T) {
	b := newBroker(t)
	id := b.register(t, caller)
	gone, err := b.blockers.Raise(t.Context(), caller, sessionInput(b, id))
	if err != nil {
		t.Fatal(err)
	}
	if err := b.keys.RemoveRecord(t.Context(), caller.Customer, gone.ID); err != nil {
		t.Fatal(err)
	}
	next := sessionInput(b, id)
	next.Question = "Which cache should it use?"
	if r, err := b.blockers.Raise(t.Context(), caller, next); err != nil || r.Duplicate {
		t.Errorf("another question: %+v, %v", r, err)
	}
}

func TestServiceRaiseDropsDuplicates(t *testing.T) {
	cases := []struct {
		name   string
		change func(b *broker, inp *blocker.Input, otherSession string)
		dup    bool
	}{
		{"the same blocker", func(*broker, *blocker.Input, string) {}, true},
		{"from another session of the agent", func(_ *broker, inp *blocker.Input, s string) { inp.SessionID = s }, true},
		{"with the options in another order",
			func(_ *broker, inp *blocker.Input, _ string) { inp.Options = []string{"sqlite", "postgres"} }, true},
		{"with other evidence, level and holds_up",
			func(_ *broker, inp *blocker.Input, _ string) {
				inp.Evidence, inp.Level, inp.HoldsUp = nil, "D", "the deploy"
			}, true},
		{"another question",
			func(_ *broker, inp *blocker.Input, _ string) { inp.Question = "Which cache should it use?" }, false},
		{"other options", func(_ *broker, inp *blocker.Input, _ string) { inp.Options = []string{"postgres", "mysql"} }, false},
		{"after the earlier one's deadline",
			func(b *broker, inp *blocker.Input, _ string) {
				b.clock.Advance(2 * time.Hour)
				*inp = sessionInput(b, inp.SessionID)
			}, false},
		{"after the window",
			func(b *broker, inp *blocker.Input, _ string) {
				b.clock.Advance(blocker.DefaultDuplicateWindow)
				*inp = sessionInput(b, inp.SessionID)
				inp.Deadline = nil
			}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			b := newBroker(t)
			id := b.register(t, caller)
			other := b.register(t, caller)
			first := sessionInput(b, id)
			first.Deadline = ptr(b.clock.Now().Add(2 * time.Hour).Format(time.RFC3339))
			earlier, err := b.blockers.Raise(t.Context(), caller, first)
			if err != nil {
				t.Fatal(err)
			}
			// Keep both sessions alive through any wait.
			b.clock.Advance(time.Minute)
			inp := sessionInput(b, id)
			tc.change(b, &inp, other)
			for _, s := range []string{id, other} {
				if _, err := b.sessions.Heartbeat(t.Context(), agentOf(caller), s, ""); err != nil {
					t.Fatal(err)
				}
			}
			got, err := b.blockers.Raise(t.Context(), caller, inp)
			if err != nil {
				t.Fatal(err)
			}
			want := 2
			if tc.dup {
				want = 1
				if got.ID != earlier.ID || !got.Duplicate {
					t.Errorf("Raise = %+v, want the earlier %s as a duplicate", got, earlier.ID)
				}
			} else if got.ID == earlier.ID || got.Duplicate {
				t.Errorf("Raise = %+v, want a new blocker", got)
			}
			if n := len(b.raised(t, alice)); n != want {
				t.Errorf("%d blockers recorded, want %d", n, want)
			}
		})
	}
}

// Two options that differ only in a secret ask the same once masked, so
// a blocker that differs from an earlier one only in a secret repeats it.
func TestServiceRaiseComparesTheMaskedText(t *testing.T) {
	b := newBroker(t)
	id := b.register(t, caller)
	inp := sessionInput(b, id)
	inp.Question = "May I rotate ghp_FAKEexample000000000000000000000000X?"
	earlier, err := b.blockers.Raise(t.Context(), caller, inp)
	if err != nil {
		t.Fatal(err)
	}
	inp.Question = "May I rotate ghp_FAKEexample111111111111111111111111X?"
	got, err := b.blockers.Raise(t.Context(), caller, inp)
	if err != nil || got.ID != earlier.ID || !got.Duplicate {
		t.Errorf("Raise = %+v, %v; want the earlier %s as a duplicate", got, err, earlier.ID)
	}
}

// A blocker of another agent, or of another customer, is not a repeat.
func TestServiceRaiseKeepsAgentsAndCustomersApart(t *testing.T) {
	b := newBroker(t)
	callers := []blocker.Caller{caller, {Agent: "builder-2", Customer: alice}, {Agent: "builder-1", Customer: bob}}
	seen := map[string]bool{}
	for _, c := range callers {
		got, err := b.blockers.Raise(t.Context(), c, sessionInput(b, b.register(t, c)))
		if err != nil {
			t.Fatal(err)
		}
		if got.Duplicate || seen[got.ID] {
			t.Errorf("%+v raised %+v", c, got)
		}
		seen[got.ID] = true
	}
}

// Stale evidence is refused even when it repeats an open blocker: the
// agent rechecks before it is told anything about the earlier one.
func TestServiceRaiseChecksEvidenceBeforeDuplicates(t *testing.T) {
	b := newBroker(t)
	id := b.register(t, caller)
	if _, err := b.blockers.Raise(t.Context(), caller, sessionInput(b, id)); err != nil {
		t.Fatal(err)
	}
	inp := sessionInput(b, id)
	inp.Evidence[0].SeenAt = b.clock.Now().Add(-time.Hour).Format(time.RFC3339)
	if _, err := b.blockers.Raise(t.Context(), caller, inp); !errors.Is(err, blocker.ErrStaleEvidence) {
		t.Errorf("err = %v, want ErrStaleEvidence", err)
	}
}

// The same blocker raised at once through two brokers on one log is
// recorded once, and every call gets its id.
func TestServiceRaiseRecordsAConcurrentRepeatOnce(t *testing.T) {
	b := newBroker(t)
	other := blocker.NewService(b.store, b.keys, blocker.Options{Clock: b.clock.Now})
	id := b.register(t, caller)
	inp := sessionInput(b, id)
	const calls = 8
	got := make([]blocker.Raised, calls)
	errs := make([]error, calls)
	var wg sync.WaitGroup
	for i := range calls {
		svc := b.blockers
		if i%2 == 1 {
			svc = other
		}
		wg.Go(func() { got[i], errs[i] = svc.Raise(t.Context(), caller, inp) })
	}
	wg.Wait()
	dups := 0
	for i := range calls {
		if errs[i] != nil {
			t.Fatalf("call %d: %v", i, errs[i])
		}
		if got[i].ID != got[0].ID {
			t.Errorf("call %d got %s, call 0 got %s", i, got[i].ID, got[0].ID)
		}
		if got[i].Duplicate {
			dups++
		}
	}
	if n := len(b.raised(t, alice)); n != 1 || dups != calls-1 {
		t.Errorf("%d blockers recorded and %d duplicates, want 1 and %d", n, dups, calls-1)
	}
}
