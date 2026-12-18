package agentsession

import (
	"reflect"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
)

func applyAll(t *testing.T, v *View, events []eventlog.Event) {
	t.Helper()
	for _, e := range events {
		if err := v.Apply(e); err != nil {
			t.Fatalf("apply %s: %v", e.Type, err)
		}
	}
}

func TestViewBuildsSessionsFromTheirEvents(t *testing.T) {
	v := NewView()
	applyAll(t, v, history(t)[:4])
	got, ok := v.Session("s1")
	if !ok {
		t.Fatal("s1 is not in the view")
	}
	want := Session{
		ID: "s1", Agent: "build-bot", Owner: "ops", Label: "release 1.2", Doing: "running tests",
		HeartbeatEvery: 30 * time.Second, RegisteredAt: t0, LastSeen: t0.Add(30 * time.Second),
		StaleAt: t0.Add(120 * time.Second), Stale: true, MarkedStaleAt: t0.Add(125 * time.Second),
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("s1 = %+v\nwant %+v", got, want)
	}

	// A heartbeat brings a stale session back; with no doing, the last one stays.
	applyAll(t, v, history(t)[4:])
	got, _ = v.Session("s1")
	if got.Stale || !got.MarkedStaleAt.IsZero() || got.LastSeen != t0.Add(200*time.Second) ||
		got.StaleAt != t0.Add(290*time.Second) || got.Doing != "running tests" {
		t.Errorf("after the late heartbeat s1 = %+v", got)
	}
}

// The board's questions: which sessions, which agents, which are stale.
func TestViewAnswersWhichAgentsAndWhichAreStale(t *testing.T) {
	v := NewView()
	applyAll(t, v, history(t)[:4])
	var ids []string
	for _, s := range v.Sessions() {
		ids = append(ids, s.ID)
	}
	if !reflect.DeepEqual(ids, []string{"s1", "s2"}) {
		t.Errorf("sessions %v, want s1 then s2 (by agent name)", ids)
	}
	wantAgents := []AgentSummary{
		{Name: "build-bot", Owner: "ops", Stale: 1},
		{Name: "docs-bot", Owner: "writers", Live: 1},
	}
	if got := v.Agents(); !reflect.DeepEqual(got, wantAgents) {
		t.Errorf("agents %+v, want %+v", got, wantAgents)
	}
}

// Due lists the live sessions whose deadline has come, and no other.
func TestDueListsLiveSessionsPastTheirDeadline(t *testing.T) {
	v := NewView()
	applyAll(t, v, history(t)[:3])
	tests := []struct {
		at   time.Time
		want []string
	}{
		{t0.Add(69 * time.Second), nil},
		{t0.Add(70 * time.Second), []string{"s2"}},
		{t0.Add(120 * time.Second), []string{"s1", "s2"}},
	}
	for _, tc := range tests {
		var got []string
		for _, s := range v.Due(tc.at) {
			got = append(got, s.ID)
		}
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("due at %s: %v, want %v", tc.at.Sub(t0), got, tc.want)
		}
	}
	applyAll(t, v, history(t)[3:4])
	if got := v.Due(t0.Add(time.Hour)); len(got) != 1 || got[0].ID != "s2" {
		t.Errorf("a session already stale is due again: %+v", got)
	}
}

// Replaying the same events gives the same state, and a snapshot restores
// it exactly.
func TestViewReplaysAndSnapshotsTheSame(t *testing.T) {
	a, b := NewView(), NewView()
	applyAll(t, a, history(t))
	applyAll(t, b, history(t))
	sa, err := a.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	sb, err := b.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	if string(sa) != string(sb) {
		t.Errorf("two replays differ:\n%s\n%s", sa, sb)
	}
	c := NewView()
	if err := c.Restore(sa); err != nil {
		t.Fatalf("restore: %v", err)
	}
	if !reflect.DeepEqual(c.Sessions(), a.Sessions()) {
		t.Errorf("restored %+v\nwant %+v", c.Sessions(), a.Sessions())
	}
	if err := c.Restore([]byte(`{"sessions":[{"id":"x"},{"id":"x"}]}`)); err == nil {
		t.Error("a snapshot with one session twice was restored")
	}
}

// Events of other kinds are not the view's and leave it as it was; its own
// events that make no sense stop it.
func TestViewIgnoresOtherEventsAndRefusesBrokenOnes(t *testing.T) {
	v := NewView()
	if err := v.Apply(eventlog.Event{Type: "dev.dispatchyard.blocker.raised", Data: []byte("x")}); err != nil {
		t.Errorf("another kind of event: %v", err)
	}
	if len(v.Sessions()) != 0 {
		t.Error("another kind of event changed the view")
	}
	reg := registered(buildBot(), "s1", "", 30*time.Second, t0, t0.Add(90*time.Second))
	badData := reg
	badData.Data = []byte(`{"session_id":`)
	newer := reg
	newer.SchemaVersion = 2
	tests := map[string]struct {
		before []eventlog.Event
		e      eventlog.Event
	}{
		"undecodable data":           {e: badData},
		"a newer schema":             {e: newer},
		"a session registered twice": {before: []eventlog.Event{reg}, e: reg},
		"a heartbeat of no session":  {e: heartbeat(buildBot(), "nope", "", t0, t0)},
		"a stale mark of no session": {e: stale(acme, "nope", t0, t0)},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			v := NewView()
			applyAll(t, v, tc.before)
			if err := v.Apply(tc.e); err == nil {
				t.Error("applied")
			}
		})
	}
}
