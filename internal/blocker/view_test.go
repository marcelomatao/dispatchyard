package blocker

import (
	"bytes"
	"errors"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/agentsession"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/sealing"
	"github.com/marcelomatao/dispatchyard/internal/store/memory"
	"github.com/marcelomatao/dispatchyard/internal/views"
)

const viewCustomer eventlog.CustomerID = "alice"

func testKeyring(t *testing.T) *sealing.Keyring {
	t.Helper()
	m, err := sealing.GenerateMasterKey(filepath.Join(t.TempDir(), "master.key"))
	if err != nil {
		t.Fatal(err)
	}
	return sealing.NewKeyring(m, sealing.NewMemoryKeyStore())
}

// logFixture is a customer's log with sessions registered through
// agentsession and blockers raised through an Intake.
type logFixture struct {
	t      *testing.T
	store  *memory.Store
	agents *agentsession.Service
	intake *Intake
	now    time.Time
}

func newLogFixture(t *testing.T) *logFixture {
	t.Helper()
	f := &logFixture{t: t, store: memory.New(), now: checkNow}
	clock := func() time.Time { return f.now }
	f.agents = agentsession.New(f.store, agentsession.Options{Clock: clock})
	f.intake = NewIntake(testKeyring(t), clock)
	return f
}

func (f *logFixture) register(agent string) string {
	f.t.Helper()
	s, err := f.agents.Register(f.t.Context(), agentsession.Agent{Customer: viewCustomer, Name: agent}, "")
	if err != nil {
		f.t.Fatal(err)
	}
	return s.ID
}

// raise records a blocker of agent in session, with the given deadline from
// now (none when zero), straight in the log.
func (f *logFixture) raise(agent, session, question string, deadline time.Duration) Blocker {
	f.t.Helper()
	in := Input{SessionID: session, Question: question, HoldsUp: "h", Level: "C"}
	if deadline != 0 {
		d := f.now.Add(deadline).Format(time.RFC3339Nano)
		in.Deadline = &d
	}
	b, e, err := f.intake.Raise(f.t.Context(), Caller{Agent: agent, Customer: viewCustomer}, in)
	if err != nil {
		f.t.Fatal(err)
	}
	head, err := f.store.Head(f.t.Context(), viewCustomer)
	if err != nil {
		f.t.Fatal(err)
	}
	if err := f.store.Append(f.t.Context(), head, []eventlog.Event{e.Seal(head)}); err != nil {
		f.t.Fatal(err)
	}
	return b
}

func (f *logFixture) view() *View {
	f.t.Helper()
	r := views.New(f.store, viewCustomer, NewView)
	if err := r.CatchUp(f.t.Context()); err != nil {
		f.t.Fatal(err)
	}
	var v *View
	r.Read(func(got *View, _ eventlog.Anchor) { v = got })
	return v
}

func ids(rs []Status) []string {
	var out []string
	for _, r := range rs {
		out = append(out, r.ID)
	}
	return out
}

func TestViewKnowsSessionsAndBlockers(t *testing.T) {
	f := newLogFixture(t)
	s1 := f.register("builder-1")
	s2 := f.register("builder-2")
	a := f.raise("builder-1", s1, "first?", 0)
	f.now = f.now.Add(time.Minute)
	b := f.raise("builder-1", s1, "second?", 30*time.Minute)
	c := f.raise("builder-2", s2, "other agent?", 0)
	v := f.view()

	if s, ok := v.Session(s1); !ok || s.Agent != "builder-1" {
		t.Errorf("Session(%s) = %+v, %v", s1, s, ok)
	}
	if _, ok := v.Session("nope"); ok {
		t.Error("an unknown session was found")
	}
	checks := Checks{DuplicateWindow: time.Hour}
	if got := ids(v.candidates("builder-1", f.now, checks)); !slices.Equal(got, []string{a.ID, b.ID}) {
		t.Errorf("builder-1's candidates = %v, want %v", got, []string{a.ID, b.ID})
	}
	if got := ids(v.candidates("builder-2", f.now, checks)); !slices.Equal(got, []string{c.ID}) {
		t.Errorf("builder-2's candidates = %v, want %v", got, []string{c.ID})
	}
	// b's deadline passes, then a's window ends.
	if got := ids(v.candidates("builder-1", f.now.Add(30*time.Minute), checks)); !slices.Equal(got, []string{a.ID}) {
		t.Errorf("after b's deadline: %v, want only %v", got, a.ID)
	}
	if got := v.candidates("builder-1", f.now.Add(time.Hour), checks); len(got) != 0 {
		t.Errorf("after the window: %v, want none", ids(got))
	}
	for _, r := range v.candidates("builder-1", f.now, checks) {
		if r.Seq == 0 {
			t.Errorf("%s has no seq", r.ID)
		}
	}
}

func TestViewSnapshotRestoreAndReplay(t *testing.T) {
	f := newLogFixture(t)
	s := f.register("builder-1")
	f.raise("builder-1", s, "first?", time.Hour)
	f.raise("builder-1", s, "second?", 0)

	snap, err := f.view().Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	again, err := f.view().Snapshot()
	if err != nil || !bytes.Equal(snap, again) {
		t.Fatalf("replaying the same log gave another state: %v", err)
	}
	restored := NewView()
	if err := restored.Restore(snap); err != nil {
		t.Fatal(err)
	}
	back, err := restored.Snapshot()
	if err != nil || !bytes.Equal(snap, back) {
		t.Errorf("restore lost state:\n got %s\nwant %s", back, snap)
	}
	if _, ok := restored.Session(s); !ok {
		t.Error("the restored view lost the session")
	}
	if err := NewView().Restore([]byte("{")); err == nil {
		t.Error("a broken snapshot was restored")
	}
}

func TestViewRefusesALogThatDisagreesWithItself(t *testing.T) {
	f := newLogFixture(t)
	s := f.register("builder-1")
	b := f.raise("builder-1", s, "q?", 0)
	events, err := f.store.Read(t.Context(), viewCustomer, 1, 10)
	if err != nil {
		t.Fatal(err)
	}
	raisedEvent := events[len(events)-1]

	v := f.view()
	if err := v.Apply(raisedEvent); err == nil {
		t.Errorf("blocker %s raised twice was taken", b.ID)
	}
	bad := raisedEvent
	bad.Data = []byte("{")
	if err := NewView().Apply(bad); err == nil {
		t.Error("a raised event whose data does not decode was taken")
	}
	newer := raisedEvent
	newer.SchemaVersion = 2
	if err := NewView().Apply(newer); err == nil {
		t.Error("a raised event of a newer data version was taken")
	}
	other := raisedEvent
	other.Type = "dev.dispatchyard.something.else"
	if err := NewView().Apply(other); err != nil {
		t.Errorf("an event of another kind: %v", err)
	}
	if !errors.Is(NewView().Apply(bad), ErrMalformed) {
		t.Error("a malformed raised event is not ErrMalformed")
	}
}

// TestViewListsBlockersWithTheirLevels checks Blockers: every raised
// blocker, in the order raised, with its level and deadline in clear.
func TestViewListsBlockersWithTheirLevels(t *testing.T) {
	f := newLogFixture(t)
	s := f.register("builder-1")
	a := f.raise("builder-1", s, "first?", time.Hour)
	in := Input{SessionID: s, Question: "second?", HoldsUp: "h", Level: "D"}
	_, e, err := f.intake.Raise(t.Context(), Caller{Agent: "builder-1", Customer: viewCustomer}, in)
	if err != nil {
		t.Fatal(err)
	}
	head, err := f.store.Head(t.Context(), viewCustomer)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.store.Append(t.Context(), head, []eventlog.Event{e.Seal(head)}); err != nil {
		t.Fatal(err)
	}
	v := f.view()
	got := v.Blockers()
	if len(got) != 2 || got[0].ID != a.ID || got[1].ID != e.Subject {
		t.Fatalf("Blockers() = %v, want %s then %s", ids(got), a.ID, e.Subject)
	}
	if got[0].Level != LevelC || got[1].Level != LevelD {
		t.Errorf("levels = %v, %v, want C, D", got[0].Level, got[1].Level)
	}
	if !got[0].Deadline.Equal(a.Deadline) || !got[1].Deadline.IsZero() {
		t.Errorf("deadlines = %v, %v, want %v and none", got[0].Deadline, got[1].Deadline, a.Deadline)
	}
	if st, ok := v.Blocker(a.ID); !ok || st.Level != LevelC {
		t.Errorf("Blocker(%s) = %+v, %v, want level C", a.ID, st, ok)
	}
}

// A reversal takes the place of a blocker's answer as often as it comes;
// one of a blocker with no answer is a log that disagrees with itself, and
// so is a second first answer.
func TestViewFollowsReversals(t *testing.T) {
	f := newLogFixture(t)
	b := f.raise("builder-1", f.register("builder-1"), "q?", 0)
	v := f.view()
	event := func(typ string, seq uint64) eventlog.Event {
		return eventlog.Event{Type: typ, Subject: b.ID, Seq: seq, SchemaVersion: 1, Data: []byte(`{"blocker_id":"` + b.ID + `"}`)}
	}
	if err := v.Apply(event(ReversedType, 10)); err == nil {
		t.Error("a reversal of no answer was taken")
	}
	for i, typ := range []string{AnsweredType, ReversedType, ReversedType} {
		seq := uint64(11 + i)
		if err := v.Apply(event(typ, seq)); err != nil {
			t.Fatal(err)
		}
		if st, _ := v.Blocker(b.ID); st.AnswerSeq != seq || st.Reversals != i {
			t.Errorf("after %s at %d: %+v", typ, seq, st)
		}
	}
	if err := v.Apply(event(AnsweredType, 14)); err == nil {
		t.Error("a second first answer was taken")
	}
}
