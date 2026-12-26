package lease

import (
	"reflect"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/resource"
)

func applyAll(t *testing.T, v *View, events []eventlog.Event) {
	t.Helper()
	for _, e := range events {
		if err := v.Apply(e); err != nil {
			t.Fatalf("apply %s: %v", e.Type, err)
		}
	}
}

// moveEvent is the event that moves lease id to state to.
func moveEvent(id string, to State, at time.Time) eventlog.Event {
	switch to {
	case Queued:
		return queued(acme, id, "no room", at)
	case Granted:
		return granted(acme, id, decision{machine: "builder-1"}, at.Add(time.Minute), at)
	case Running:
		return started(acme, "node:builder-1", id, at)
	case Released:
		return released(acme, "agent:build-bot", id, ReasonReleased, Amounts{}, at)
	case TakenBack:
		return takenBack(acme, id, "tight", at)
	}
	return requested(buildBot(), id, testStep(), Amounts{}, "", at)
}

// path is the events that bring lease id from requested to state s by the
// shortest allowed path.
func path(id string, s State) []eventlog.Event {
	steps := map[State][]State{
		Requested: nil, Queued: {Queued}, Granted: {Granted}, Running: {Granted, Running},
		TakenBack: {Granted, TakenBack}, Released: {Released},
	}
	events := []eventlog.Event{requested(buildBot(), id, testStep(), Amounts{}, "", t0)}
	for i, to := range steps[s] {
		events = append(events, moveEvent(id, to, t0.Add(time.Duration(i+1)*time.Second)))
	}
	return events
}

// The view takes every move a lease may make, and refuses every other one
// as the log disagreeing with itself, from every state to every state.
func TestViewTakesOnlyTheAllowedMoves(t *testing.T) {
	for _, from := range States() {
		for _, to := range States() {
			if to == Requested {
				continue // requested opens a lease; a second one is tested below
			}
			v := NewView()
			applyAll(t, v, path("l1", from))
			err := v.Apply(moveEvent("l1", to, t0.Add(time.Hour)))
			if allowed := from.CanMoveTo(to); allowed != (err == nil) {
				t.Errorf("%s -> %s: Apply error = %v, want allowed = %v", from, to, err, allowed)
			}
			l, _ := v.Lease("l1")
			if err == nil && (l.State != to || !l.MovedAt.Equal(t0.Add(time.Hour))) {
				t.Errorf("%s -> %s: lease is %s, moved at %v", from, to, l.State, l.MovedAt)
			}
		}
	}
	v := NewView()
	applyAll(t, v, path("l1", Requested))
	if err := v.Apply(requested(buildBot(), "l1", testStep(), Amounts{}, "", t0)); err == nil {
		t.Error("a lease requested twice was taken")
	}
	if err := NewView().Apply(moveEvent("nowhere", Granted, t0)); err == nil {
		t.Error("a move of a lease never requested was taken")
	}
}

// A lease's life as the view tells it, and what it holds at each move.
func TestViewBuildsALease(t *testing.T) {
	v := NewView()
	est := Amounts{MemoryBytes: 8 << 30}
	applyAll(t, v, []eventlog.Event{
		requested(buildBot(), "l1", testStep(), est, "", t0),
		queued(acme, "l1", "no machine has room", t0.Add(time.Second)),
		granted(acme, "l1", decision{machine: "builder-1"}, t0.Add(3*time.Minute), t0.Add(2*time.Minute)),
		started(acme, "node:builder-1", "l1", t0.Add(150*time.Second)),
		released(acme, "agent:build-bot", "l1", ReasonReleased, Amounts{MemoryBytes: 6 << 30}, t0.Add(time.Hour)),
	})
	got, _ := v.Lease("l1")
	want := Lease{
		ID: "l1", SessionID: "s1", Agent: "build-bot", Owner: "ops", Step: testStep(), Estimate: est,
		State: Released, Reason: ReasonReleased, Machine: "builder-1", Room: Room{MemoryBytes: 8 * gib, DiskBytes: 5 * gib}, LapsesAt: t0.Add(3 * time.Minute),
		Used: Amounts{MemoryBytes: 6 << 30}, RequestedAt: t0, GrantedAt: t0.Add(2 * time.Minute), MovedAt: t0.Add(time.Hour),
		StartedAt: t0.Add(150 * time.Second), EndedAt: t0.Add(time.Hour),
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("l1 = %+v\nwant %+v", got, want)
	}
}

// A grant holds one machine or one account, never both or neither, and a
// lease is released for a known reason only.
func TestViewRefusesBadMoves(t *testing.T) {
	bad := map[string]eventlog.Event{
		"a grant of nothing":      granted(acme, "l1", decision{}, t0, t0),
		"a grant of both":         granted(acme, "l1", decision{machine: "builder-1", account: "anthropic-main"}, t0, t0),
		"a release for no reason": released(acme, "broker", "l1", "because", Amounts{}, t0),
	}
	for name, e := range bad {
		v := NewView()
		applyAll(t, v, path("l1", Requested))
		if err := v.Apply(e); err == nil {
			t.Errorf("%s was taken", name)
		}
	}
	newer := requested(buildBot(), "l2", testStep(), Amounts{}, "", t0)
	newer.SchemaVersion = 2
	if err := NewView().Apply(newer); err == nil {
		t.Error("an event of another schema version was taken")
	}
}

func TestViewLapsedGrants(t *testing.T) {
	v := NewView()
	applyAll(t, v, path("granted", Granted))
	applyAll(t, v, path("running", Running))
	lapsesAt := t0.Add(time.Second + time.Minute)
	if got := v.Lapsed(lapsesAt.Add(-time.Nanosecond)); len(got) != 0 {
		t.Errorf("lapsed before their time: %v", got)
	}
	got := v.Lapsed(lapsesAt)
	if len(got) != 1 || got[0].ID != "granted" {
		t.Errorf("lapsed = %v, want only the granted lease whose step never started", got)
	}
}

func TestViewSnapshotRestores(t *testing.T) {
	v := NewView()
	applyAll(t, v, path("l1", Running))
	applyAll(t, v, path("l2", Queued))
	b, err := v.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	c := NewView()
	if err := c.Restore(b); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(c.Leases(), v.Leases()) {
		t.Errorf("restored %+v, want %+v", c.Leases(), v.Leases())
	}
	next := moveEvent("l1", Released, t0.Add(time.Hour))
	applyAll(t, v, []eventlog.Event{next})
	applyAll(t, c, []eventlog.Event{next})
	if !reflect.DeepEqual(c.Leases(), v.Leases()) {
		t.Error("the restored view went on differently")
	}
	for name, snap := range map[string]string{
		"a lease twice": `{"leases":[{"id":"x","state":"queued"},{"id":"x","state":"queued"}]}`,
		"no such state": `{"leases":[{"id":"x","state":"lapsed"}]}`,
	} {
		if err := NewView().Restore([]byte(snap)); err == nil {
			t.Errorf("a snapshot with %s was restored", name)
		}
	}
}

// The view follows each machine's reports and moves it between its bands
// under its policy, and the snapshot keeps which machines are tight.
func TestViewFollowsTheBands(t *testing.T) {
	report := func(free uint64, at time.Time) eventlog.Event {
		e, err := resource.MachineReported(acme, "node:builder-1", resource.Machine{
			Name: "builder-1", Memory: resource.Amount{Total: 100, Free: free}, Disk: resource.Amount{Total: 100, Free: 100},
		}, at)
		if err != nil {
			t.Fatal(err)
		}
		return e
	}
	v := NewView()
	applyAll(t, v, []eventlog.Event{report(50, t0), report(9, t0.Add(time.Second))})
	if !v.Tight("builder-1") {
		t.Fatal("builder-1 at 91% used is not tight")
	}
	applyAll(t, v, []eventlog.Event{report(15, t0.Add(2*time.Second))})
	if !v.Tight("builder-1") {
		t.Error("builder-1 eased at 85% used, above the leaving line")
	}
	b, err := v.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	c := NewView()
	if err := c.Restore(b); err != nil {
		t.Fatal(err)
	}
	if !c.Tight("builder-1") {
		t.Error("the restored view lost that builder-1 is tight")
	}
	applyAll(t, c, []eventlog.Event{report(25, t0.Add(3*time.Second))})
	if c.Tight("builder-1") || c.Tight("nowhere") {
		t.Error("builder-1 at 75% used is still tight, or a machine that never reported is")
	}
}
