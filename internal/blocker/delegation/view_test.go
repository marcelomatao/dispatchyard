package delegation

import (
	"errors"
	"reflect"
	"testing"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
)

func replay(t *testing.T, events ...eventlog.Event) *View {
	t.Helper()
	v := NewView()
	for i, e := range events {
		e.Seq = uint64(i + 1)
		if err := v.Apply(e); err != nil {
			t.Fatalf("Apply(%s): %v", e.Type, err)
		}
	}
	return v
}

func TestViewRebuildsDelegations(t *testing.T) {
	second := staging()
	second.ID, second.Agent, second.Scope.Agents = "dlg_2", "night-manager", []string{"builder"}
	events := []eventlog.Event{
		mustGranted(t, staging()),
		{ID: "e_other", Source: "/x", Type: "dev.dispatchyard.something.else", Customer: "acme", Actor: "broker"},
		mustGranted(t, second),
		mustRevoked(t, "acme", "dlg_1", "admin2@example.com", now),
	}
	v := replay(t, events...)
	got := v.Delegations()
	revoked := staging()
	revoked.RevokedAt, revoked.RevokedBy = now, "admin2@example.com"
	if want := []Delegation{revoked, second}; !reflect.DeepEqual(got, want) {
		t.Errorf("Delegations =\n%+v\nwant\n%+v", got, want)
	}
	if !reflect.DeepEqual(replay(t, events...).Delegations(), got) {
		t.Error("replaying the same events twice gave another state")
	}
	got[1].Scope.Agents[0] = "changed"
	if v.Delegations()[1].Scope.Agents[0] != "builder" {
		t.Error("changing what Delegations returned changed the view")
	}
	if d, ok := v.Delegation("dlg_2"); !ok || d.Agent != "night-manager" {
		t.Errorf("Delegation(dlg_2) = %+v, %v", d, ok)
	}
	if _, ok := v.Delegation("dlg_9"); ok {
		t.Error("Delegation of an unknown id was found")
	}
}

func TestViewSnapshotRoundTrips(t *testing.T) {
	second := staging()
	second.ID = "dlg_2"
	v := replay(t, mustGranted(t, staging()), mustGranted(t, second),
		mustRevoked(t, "acme", "dlg_2", "root@example.com", now))
	snap, err := v.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	restored := NewView()
	if err := restored.Restore(snap); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(restored.Delegations(), v.Delegations()) {
		t.Errorf("restored %+v, want %+v", restored.Delegations(), v.Delegations())
	}
	if err := restored.Restore([]byte(`{"delegations":[{"id":"a"},{"id":"a"}]}`)); err == nil {
		t.Error("a snapshot holding one delegation twice was restored")
	}
	if err := restored.Restore([]byte(`{`)); err == nil {
		t.Error("a broken snapshot was restored")
	}
}

// A log that disagrees with itself stops the view.
func TestViewRefusesALogThatDisagreesWithItself(t *testing.T) {
	g := mustGranted(t, staging())
	r := mustRevoked(t, "acme", "dlg_1", "root@example.com", now)
	broken := func(change func(*eventlog.Event)) eventlog.Event {
		e := mustGranted(t, staging())
		change(&e)
		return e
	}
	tests := map[string][]eventlog.Event{
		"granted twice":          {g, g},
		"revoked twice":          {g, r, r},
		"revoked, never granted": {r},
		"another data version":   {broken(func(e *eventlog.Event) { e.SchemaVersion = 2 })},
		"data that does not decode": {broken(func(e *eventlog.Event) {
			e.Data = []byte(`{`)
		})},
		"data naming another delegation": {broken(func(e *eventlog.Event) { e.Subject = "dlg_9" })},
		"an actor that is not a person":  {broken(func(e *eventlog.Event) { e.Actor = "agent:mgr" })},
		"a level that is not one": {broken(func(e *eventlog.Event) {
			e.Data = []byte(`{"delegation_id":"dlg_1","agent":"m","max_level":"E","agents":["a"],"expires_at":"2026-12-19T09:00:00Z"}`)
		})},
	}
	for name, events := range tests {
		t.Run(name, func(t *testing.T) {
			v := NewView()
			var err error
			for _, e := range events {
				if err = v.Apply(e); err != nil {
					break
				}
			}
			if !errors.Is(err, ErrMalformed) {
				t.Errorf("Apply: %v, want ErrMalformed", err)
			}
		})
	}
}
