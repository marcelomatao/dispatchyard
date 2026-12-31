package rules_test

import (
	"bytes"
	"errors"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/rules"
	"github.com/marcelomatao/dispatchyard/internal/sealing"
)

var now = time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)

// The view refuses a log that disagrees with itself, and comes back from
// its snapshot as it was.
func TestView(t *testing.T) {
	event := func(typ, data string) eventlog.Event {
		return eventlog.Event{Type: typ, Subject: "rul_1", Data: []byte(data), Actor: "person:ana", SchemaVersion: 1, Time: now}
	}
	v1 := event(rules.ProposedType, `{"rule_id":"rul_1","version":1,"sealed":"AA=="}`)
	yes := event(rules.ConfirmedType, `{"rule_id":"rul_1","version":1}`)
	byAgent, newer := v1, v1
	byAgent.Actor, newer.SchemaVersion = "agent:bot", 2
	for name, events := range map[string][]eventlog.Event{
		"confirmed with no proposal": {yes},
		"confirmed twice":            {v1, yes, yes},
		"another version confirmed":  {v1, event(rules.ConfirmedType, `{"rule_id":"rul_1","version":2}`)},
		"version 1 proposed twice":   {v1, v1},
		"a first version that is 2":  {event(rules.ProposedType, `{"rule_id":"rul_1","version":2,"sealed":"AA=="}`)},
		"a proposal with no rule":    {event(rules.ProposedType, `{"rule_id":"rul_1","version":1}`)},
		"another rule's id":          {event(rules.ProposedType, `{"rule_id":"rul_2","version":1,"sealed":"AA=="}`)},
		"an agent's proposal":        {byAgent},
		"a newer data version":       {newer},
		"a removal of no record":     {event(sealing.RecordRemovedType, `{}`)},
		"removed twice":              {v1, event(rules.RemovedType, `{"rule_id":"rul_1"}`), event(rules.RemovedType, `{"rule_id":"rul_1"}`)},
	} {
		v := rules.NewView()
		var err error
		for _, e := range events {
			if err != nil {
				t.Errorf("%s: stopped early: %v", name, err)
			}
			err = v.Apply(e)
		}
		if !errors.Is(err, rules.ErrMalformed) {
			t.Errorf("%s: %v, want ErrMalformed", name, err)
		}
	}
	v, back := rules.NewView(), rules.NewView()
	for _, e := range []eventlog.Event{v1, yes, event(rules.ProposedType, `{"rule_id":"rul_1","version":2,"sealed":"AA=="}`), event("dev.dispatchyard.other", "{}"),
		event(sealing.RecordRemovedType, `{"record":"rul_1"}`), event(sealing.RecordRemovedType, `{"record":"blk_1"}`), event(sealing.KeyDestroyedType, "")} {
		if err := v.Apply(e); err != nil {
			t.Fatal(err)
		}
	}
	snap, err := v.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	if err := back.Restore(snap); err != nil {
		t.Fatal(err)
	}
	if again, err := back.Snapshot(); err != nil || !bytes.Equal(again, snap) || !bytes.Contains(snap, []byte(`"removed":["blk_1","rul_1"],"destroyed":true`)) {
		t.Errorf("restored %s, %v; want %s", again, err, snap)
	}
}
