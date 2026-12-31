package feed

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/agentsession"
	"github.com/marcelomatao/dispatchyard/internal/blocker"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/lease"
)

var t0 = time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)

// The fake sealer's ciphertext and the raised blocker's text, which no
// follower may receive.
const (
	sealedMark   = "CIPHERTEXT-MARK"
	questionMark = "QUESTION-MARK"
)

// fakeSealer "seals" by replacing the plaintext with a mark.
type fakeSealer struct{}

func (fakeSealer) Encrypt(context.Context, eventlog.CustomerID, string, []byte, []byte) ([]byte, error) {
	return []byte(sealedMark), nil
}

// raisedEvent returns the event that records a blocker raised by
// build-bot of acme at t0, not yet in a chain.
func raisedEvent(t *testing.T, deadline *string) eventlog.Event {
	t.Helper()
	in := blocker.NewIntake(fakeSealer{}, func() time.Time { return t0 })
	_, e, err := in.Raise(t.Context(), blocker.Caller{Agent: "build-bot", Customer: "acme"}, blocker.Input{
		SessionID: "s1", Question: questionMark + " ship it?", HoldsUp: "the release " + questionMark,
		Options: []string{"yes " + questionMark, "no"}, Level: "C", Deadline: deadline,
		Evidence: []blocker.EvidenceInput{{SeenAt: "2026-12-18T08:59:00Z", Text: "log " + questionMark}},
	})
	if err != nil {
		t.Fatal(err)
	}
	return e
}

// sessionEvent returns an event of an agent session with data, as
// agentsession writes it.
func sessionEvent(t *testing.T, typ string, data map[string]any) eventlog.Event {
	t.Helper()
	b, err := json.Marshal(data)
	if err != nil {
		t.Fatal(err)
	}
	return eventlog.Event{ID: "evt1", Source: "/agent-sessions", Type: typ, Subject: "s1", Time: t0,
		DataContentType: "application/json", Data: b, Customer: "acme", Actor: "agent:build-bot",
		Seq: 7, SchemaVersion: 1}
}

// dataJSON returns Data(e) as a JSON object, decoded back, or nil.
func dataJSON(t *testing.T, e eventlog.Event) map[string]any {
	t.Helper()
	b, err := json.Marshal(Data(e))
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

// A raised blocker's data is what routing and deadlines need, in clear,
// and nothing of its sealed content: not the text, nor the ciphertext.
func TestDataOfARaisedBlockerHasNoSealedContent(t *testing.T) {
	deadline := "2026-12-18T10:00:00Z"
	e := raisedEvent(t, &deadline)
	b, err := json.Marshal(Data(e))
	if err != nil {
		t.Fatal(err)
	}
	for _, mark := range []string{sealedMark, questionMark, "evidence", "question", "sealed"} {
		if strings.Contains(string(b), mark) {
			t.Errorf("data %s holds %q", b, mark)
		}
	}
	got := dataJSON(t, e)
	want := map[string]any{"blocker_id": e.Subject, "session_id": "s1", "agent": "build-bot",
		"level": "C", "deadline": deadline}
	if len(got) != len(want) {
		t.Errorf("data = %v, want %v", got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("data[%s] = %v, want %v", k, got[k], v)
		}
	}
}

func TestDataOfARaisedBlockerWithoutADeadline(t *testing.T) {
	got := dataJSON(t, raisedEvent(t, nil))
	if _, ok := got["deadline"]; ok || got["level"] != "C" {
		t.Errorf("data = %v, want a level and no deadline", got)
	}
}

// A session's events keep their allowlisted fields and drop the rest.
func TestDataOfSessionEvents(t *testing.T) {
	extra := map[string]any{"token": "SECRET", "session_id": "s1", "stale_at": "2026-12-18T09:01:30Z"}
	for typ, want := range map[string]map[string]any{
		agentsession.TypeRegistered: {"session_id": "s1", "agent": "", "label": "", "heartbeat_seconds": float64(0),
			"stale_at": "2026-12-18T09:01:30Z"},
		agentsession.TypeHeartbeat: {"session_id": "s1", "doing": "", "stale_at": "2026-12-18T09:01:30Z"},
		agentsession.TypeStale:     {"session_id": "s1", "stale_at": "2026-12-18T09:01:30Z"},
	} {
		t.Run(typ, func(t *testing.T) {
			got := dataJSON(t, sessionEvent(t, typ, extra))
			if len(got) != len(want) {
				t.Errorf("data = %v, want %v", got, want)
			}
			for k, v := range want {
				if got[k] != v {
					t.Errorf("data[%s] = %v, want %v", k, got[k], v)
				}
			}
		})
	}
}

// An event of a type or version the broker does not know, or whose data
// does not decode, has no data: a field is sent only once it is known to
// be safe to send.
func TestDataOfUnknownEventsIsNil(t *testing.T) {
	for name, e := range map[string]eventlog.Event{
		"unknown type": sessionEvent(t, "dev.dispatchyard.agent.session.renamed", map[string]any{"secret": "x"}),
		"undecodable": func() eventlog.Event {
			e := sessionEvent(t, agentsession.TypeStale, nil)
			e.Data = []byte("{")
			return e
		}(),
		"blocker change": sessionEvent(t, "dev.dispatchyard.blocker.reworded", map[string]any{"question": "x"}),
		"version 2": func() eventlog.Event {
			e := sessionEvent(t, agentsession.TypeStale, map[string]any{"session_id": "s1"})
			e.SchemaVersion = 2
			return e
		}(),
	} {
		t.Run(name, func(t *testing.T) {
			if d := Data(e); d != nil {
				t.Errorf("Data = %#v, want nil", d)
			}
		})
	}
}

// A lease's events give what an agent needs to follow its own leases: no
// step's repository or command, nor what a step used.
func TestDataOfLeaseEvents(t *testing.T) {
	extra := map[string]any{
		"lease_id": "lse_1", "session_id": "s1", "agent": "build-bot", "reason": "no room",
		"step":    map[string]any{"kind": "test", "urgency": "high", "repo": "secret-repo", "command": "make secret"},
		"machine": "builder-1", "account": "", "lapses_at": "2026-12-23T09:05:00Z",
		"used": map[string]any{"memory_bytes": 7}, "key_id": "k1",
	}
	for typ, want := range map[string]string{
		lease.TypeRequested:  `{"agent":"build-bot","lease_id":"lse_1","session_id":"s1","step":{"kind":"test","urgency":"high"}}`,
		lease.TypeQueued:     `{"lease_id":"lse_1","reason":"no room"}`,
		lease.TypeGranted:    `{"account":"","lapses_at":"2026-12-23T09:05:00Z","lease_id":"lse_1","machine":"builder-1"}`,
		lease.TypeStarted:    `{"lease_id":"lse_1"}`,
		lease.TypeReleased:   `{"lease_id":"lse_1","reason":"no room"}`,
		lease.TypeTakenBack:  `{"lease_id":"lse_1","reason":"no room"}`,
		lease.TypeOwnerAsked: `null`,
		lease.TypeMeasured:   `null`,
	} {
		got, err := json.Marshal(dataJSON(t, sessionEvent(t, typ, extra)))
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != want {
			t.Errorf("%s: data %s, want %s", typ, got, want)
		}
	}
}
