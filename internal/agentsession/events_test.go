package agentsession

import (
	"encoding/json"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
)

const acme eventlog.CustomerID = "acme"

var t0 = time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)

func buildBot() Agent { return Agent{Customer: acme, Name: "build-bot", Owner: "ops"} }

// history is a session's life: registered, a heartbeat, stale, revived by
// a heartbeat; and a second session of another agent that stays alive.
func history(t *testing.T) []eventlog.Event {
	t.Helper()
	other := Agent{Customer: acme, Name: "docs-bot", Owner: "writers"}
	events := []eventlog.Event{
		registered(buildBot(), "s1", "release 1.2", 30*time.Second, t0, t0.Add(90*time.Second)),
		heartbeat(buildBot(), "s1", "running tests", t0.Add(30*time.Second), t0.Add(120*time.Second)),
		registered(other, "s2", "", 10*time.Second, t0.Add(40*time.Second), t0.Add(70*time.Second)),
		stale(acme, "s1", t0.Add(120*time.Second), t0.Add(125*time.Second)),
		heartbeat(buildBot(), "s1", "", t0.Add(200*time.Second), t0.Add(290*time.Second)),
		heartbeat(other, "s2", "writing", t0.Add(60*time.Second), t0.Add(90*time.Second)),
	}
	return events
}

// Every event is one the log takes, and each says what it is and whose.
func TestEventsAreValid(t *testing.T) {
	for _, e := range history(t) {
		if err := e.Validate(); err != nil {
			t.Errorf("%s: %v", e.Type, err)
		}
		if e.Customer != acme || e.Subject == "" || e.DataContentType != "application/json" {
			t.Errorf("%s: customer %q, subject %q, content type %q", e.Type, e.Customer, e.Subject, e.DataContentType)
		}
	}
}

// The data of each event is the documented JSON, which other readers of
// the log rely on.
func TestEventDataIsTheDocumentedJSON(t *testing.T) {
	tests := map[string]struct {
		e    eventlog.Event
		want string
	}{
		TypeRegistered: {registered(buildBot(), "s1", "release", 30*time.Second, t0, t0.Add(90*time.Second)),
			`{"session_id":"s1","agent":"build-bot","owner":"ops","label":"release",` +
				`"heartbeat_seconds":30,"stale_at":"2026-12-18T09:01:30Z"}`},
		TypeHeartbeat: {heartbeat(buildBot(), "s1", "testing", t0, t0.Add(90*time.Second)),
			`{"session_id":"s1","doing":"testing","stale_at":"2026-12-18T09:01:30Z"}`},
		TypeStale: {stale(acme, "s1", t0.Add(90*time.Second), t0.Add(95*time.Second)),
			`{"session_id":"s1","stale_at":"2026-12-18T09:01:30Z"}`},
	}
	for typ, tc := range tests {
		if tc.e.Type != typ {
			t.Errorf("type %q, want %q", tc.e.Type, typ)
		}
		var got, want any
		if err := errors.Join(json.Unmarshal(tc.e.Data, &got), json.Unmarshal([]byte(tc.want), &want)); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s data %s, want %s", typ, tc.e.Data, tc.want)
		}
	}
}
