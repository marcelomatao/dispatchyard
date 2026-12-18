package answer

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/blocker"
)

// Before any answer the agent learns its blocker is pending, with the
// blocker as the broker recorded it, after waiting as long as it asked.
func TestServiceWaitIsPendingUntilAnswered(t *testing.T) {
	b := newBroker(t)
	id := b.raise(t, builder, "Ship it?")
	st, err := b.answers.Wait(t.Context(), builder, id, 10*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	if st.Standing != Pending || st.Blocker.ID != id || st.Blocker.Question != "Ship it?" ||
		st.Blocker.Customer != "acme" || len(st.Blocker.Evidence) != 1 {
		t.Errorf("Wait = %+v, want pending with the blocker", st)
	}
}

// An answer recorded while the agent waits ends the wait with it, and every
// later call gives the same signed answer, which verifies.
func TestServiceWaitGetsTheAnswerWhenItComes(t *testing.T) {
	b := newBroker(t)
	id := b.raise(t, builder, "Ship it?")
	got := make(chan State, 1)
	errs := make(chan error, 1)
	go func() {
		st, err := b.answers.Wait(t.Context(), builder, id, time.Minute)
		got <- st
		errs <- err
	}()
	a, err := b.answers.Answer(t.Context(), given(id))
	if err != nil {
		t.Fatal(err)
	}
	st := <-got
	if err := <-errs; err != nil {
		t.Fatal(err)
	}
	if st.Standing != Answered || !equalAnswers(st.Answer, a) {
		t.Fatalf("Wait = %+v, want the answer %+v", st, a)
	}
	if err := Verify(st.Answer, st.Blocker, b.clock.Now(), testKeys(t)); err != nil {
		t.Errorf("the answer does not verify against the blocker Wait returned: %v", err)
	}
	for range 3 {
		again, err := b.answers.Wait(t.Context(), builder, id, time.Minute)
		if err != nil || again.Standing != Answered || again.Answer.Wire() != a.Wire() {
			t.Errorf("Wait again = %+v, %v; want the same signed answer", again, err)
		}
	}
}

// With no answer by its deadline, a blocker is expired.
func TestServiceWaitAfterTheDeadline(t *testing.T) {
	b := newBroker(t)
	id := b.raise(t, builder, "Ship it?")
	b.clock.Advance(time.Hour)
	st, err := b.answers.Wait(t.Context(), builder, id, time.Minute)
	if err != nil || st.Standing != Expired || st.Blocker.ID != id {
		t.Errorf("Wait = %+v, %v; want expired", st, err)
	}
}

// Only the agent that raised a blocker waits on it: another agent of the
// customer, an agent of another customer and an unknown id get the same
// refusal.
func TestServiceWaitIsTheRaisingAgentsOnly(t *testing.T) {
	b := newBroker(t)
	id := b.raise(t, builder, "Ship it?")
	for _, tc := range []struct {
		name string
		c    blocker.Caller
		id   string
	}{
		{"another agent", blocker.Caller{Agent: "tester", Customer: "acme"}, id},
		{"another customer", blocker.Caller{Agent: "builder", Customer: "globex"}, id},
		{"an unknown blocker", builder, "blk_nope"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := b.answers.Wait(t.Context(), tc.c, tc.id, time.Millisecond); !errors.Is(err, ErrNoBlocker) {
				t.Errorf("err = %v, want ErrNoBlocker", err)
			}
		})
	}
}

// A wait ends with its context.
func TestServiceWaitEndsWithItsContext(t *testing.T) {
	b := newBroker(t)
	id := b.raise(t, builder, "Ship it?")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := b.answers.Wait(ctx, builder, id, time.Minute); !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want context.Canceled", err)
	}
}
