package answer

import (
	"errors"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/blocker"
)

// TestServiceReadsBlockersAndAnswers checks the reads the admin API makes:
// the blockers by their clear fields, one blocker opened, and the answer
// recorded for it, each for its own customer only.
func TestServiceReadsBlockersAndAnswers(t *testing.T) {
	b := newBroker(t)
	first := b.raise(t, builder, "Ship it?")
	second := b.raise(t, builder, "Roll back?")
	other := b.raise(t, blocker.Caller{Agent: "builder", Customer: "globex"}, "Theirs?")
	b.clock.Advance(time.Minute)
	if _, err := b.answers.Answer(t.Context(), given(first)); err != nil {
		t.Fatal(err)
	}

	list, err := b.answers.Blockers(t.Context(), "acme")
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 || list[0].ID != first || list[1].ID != second {
		t.Fatalf("Blockers(acme) = %+v, want %s then %s", list, first, second)
	}
	if list[0].AnswerSeq == 0 || list[1].AnswerSeq != 0 || list[0].Level != blocker.LevelC {
		t.Errorf("Blockers(acme) = %+v, want the first answered, both at level C", list)
	}

	got, st, err := b.answers.Blocker(t.Context(), "acme", first)
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != first || got.Question != "Ship it?" || st.ID != first || st.AnswerSeq == 0 {
		t.Errorf("Blocker(%s) = %+v, %+v", first, got, st)
	}
	rec, err := b.answers.Recorded(t.Context(), "acme", first)
	if err != nil {
		t.Fatal(err)
	}
	if rec.Answer.BlockerID != first || rec.Answer.Option != "yes" || rec.Reason != "the tests pass" {
		t.Errorf("Recorded(%s) = %+v", first, rec)
	}

	for _, tc := range []struct {
		name string
		err  error
		want error
	}{
		{"another customer's blocker", errOf2(b.answers.Blocker(t.Context(), "acme", other)), ErrNoBlocker},
		{"an unknown blocker", errOf2(b.answers.Blocker(t.Context(), "acme", "blk_nope")), ErrNoBlocker},
		{"the answer to an open blocker", errOf(b.answers.Recorded(t.Context(), "acme", second)), ErrNotAnswered},
		{"the answer to another customer's blocker", errOf(b.answers.Recorded(t.Context(), "acme", other)), ErrNoBlocker},
	} {
		if !errors.Is(tc.err, tc.want) {
			t.Errorf("%s: err = %v, want %v", tc.name, tc.err, tc.want)
		}
	}
}

func errOf[A any](_ A, err error) error          { return err }
func errOf2[A, B any](_ A, _ B, err error) error { return err }
