package blocker

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
)

// answered appends an answer.recorded event for blocker id, with only the
// field the view reads, straight in the log, and returns its seq.
func (f *logFixture) answered(id string) uint64 {
	f.t.Helper()
	data, err := json.Marshal(map[string]string{"blocker_id": id})
	if err != nil {
		f.t.Fatal(err)
	}
	head, err := f.store.Head(f.t.Context(), viewCustomer)
	if err != nil {
		f.t.Fatal(err)
	}
	e := eventlog.Event{
		ID: "evt_answer_" + id, Source: "/answer", Type: AnsweredType, Subject: id, Time: f.now,
		DataContentType: "application/json", Data: data, Customer: viewCustomer,
		Actor: "person:ana", SchemaVersion: 1,
	}.Seal(head)
	if err := f.store.Append(f.t.Context(), head, []eventlog.Event{e}); err != nil {
		f.t.Fatal(err)
	}
	return e.Seq
}

// An answered blocker is no longer open: a new blocker cannot repeat it,
// and the view says which event answered it.
func TestViewKnowsAnsweredBlockers(t *testing.T) {
	f := newLogFixture(t)
	s := f.register("builder-1")
	a := f.raise("builder-1", s, "first?", time.Hour)
	b := f.raise("builder-1", s, "second?", 0)
	seq := f.answered(a.ID)
	v := f.view()

	got, ok := v.Blocker(a.ID)
	if !ok || got.AnswerSeq != seq || got.Agent != "builder-1" || got.SessionID != s || got.Seq == 0 ||
		!got.Deadline.Equal(a.Deadline) {
		t.Errorf("Blocker(%s) = %+v, %v; want answered by seq %d", a.ID, got, ok, seq)
	}
	if got, ok := v.Blocker(b.ID); !ok || got.AnswerSeq != 0 {
		t.Errorf("Blocker(%s) = %+v, %v; want unanswered", b.ID, got, ok)
	}
	if _, ok := v.Blocker("blk_nope"); ok {
		t.Error("an unknown blocker was found")
	}
	if got := ids(v.candidates("builder-1", f.now, Checks{DuplicateWindow: time.Hour})); !slices.Equal(got, []string{b.ID}) {
		t.Errorf("candidates = %v, want only the unanswered %s", got, b.ID)
	}

	snap, err := v.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	restored := NewView()
	if err := restored.Restore(snap); err != nil {
		t.Fatal(err)
	}
	if got, _ := restored.Blocker(a.ID); got.AnswerSeq != seq {
		t.Errorf("the restored view lost the answer: %+v", got)
	}
}

// An answer to a blocker the log does not hold, a second answer, an answer
// whose data names another blocker and one of a newer data version mean the
// log disagrees with itself.
func TestViewRefusesAnAnswerThatDoesNotFit(t *testing.T) {
	f := newLogFixture(t)
	s := f.register("builder-1")
	a := f.raise("builder-1", s, "first?", 0)
	f.answered(a.ID)
	events, err := f.store.Read(t.Context(), viewCustomer, 1, 10)
	if err != nil {
		t.Fatal(err)
	}
	answer := events[len(events)-1]

	if err := f.view().Apply(answer); err == nil {
		t.Error("a second answer to the same blocker was taken")
	}
	if err := NewView().Apply(answer); err == nil {
		t.Error("an answer to a blocker the view does not hold was taken")
	}
	moved := answer
	moved.Subject = "blk_other"
	if err := NewView().Apply(moved); err == nil {
		t.Error("an answer whose data names another blocker was taken")
	}
	newer := answer
	newer.SchemaVersion = 2
	if err := NewView().Apply(newer); err == nil {
		t.Error("an answer of a newer data version was taken")
	}
}
