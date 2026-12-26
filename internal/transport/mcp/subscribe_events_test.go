package mcptransport

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/agentsession"
	"github.com/marcelomatao/dispatchyard/internal/blocker"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
)

// The fake sealer's ciphertext and the raised blocker's text, which no
// subscriber may receive.
const (
	sealedMark   = "CIPHERTEXT-MARK"
	questionMark = "QUESTION-MARK"
)

// fakeSealer "seals" by replacing the plaintext with a mark.
type fakeSealer struct{}

func (fakeSealer) Encrypt(context.Context, eventlog.CustomerID, string, []byte, []byte) ([]byte, error) {
	return []byte(sealedMark), nil
}

// raisedEvent returns the event that records a blocker raised by caller
// at t0, not yet in a chain.
func raisedEvent(t *testing.T, caller Caller, deadline *string) eventlog.Event {
	t.Helper()
	in := blocker.NewIntake(fakeSealer{}, func() time.Time { return t0 })
	_, e, err := in.Raise(t.Context(), blocker.Caller{Agent: caller.Agent, Customer: caller.Customer}, blocker.Input{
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

// asJSON returns v as a JSON object, decoded back.
func asJSON(t *testing.T, v any) map[string]any {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

// A raised blocker reaches subscribers with what routing and deadlines
// need, in clear, and nothing of its sealed content: not the text, and
// not the ciphertext either.
func TestSubscribedBlockerCarriesNoSealedContent(t *testing.T) {
	deadline := "2026-12-18T12:00:00Z"
	e := raisedEvent(t, buildBot, &deadline)
	e.Seq = 3
	got := deliveredOf("sub_1", "blocker", e)
	b, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{sealedMark, questionMark, "sealed", "evidence"} {
		if strings.Contains(string(b), secret) {
			t.Errorf("the delivered event holds %q: %s", secret, b)
		}
	}
	m := asJSON(t, got)
	data, _ := m["data"].(map[string]any)
	want := map[string]any{"blocker_id": e.Subject, "session_id": "s1", "agent": "build-bot",
		"level": "C", "deadline": deadline}
	if len(data) != len(want) {
		t.Errorf("data = %v, want %v", data, want)
	}
	for k, v := range want {
		if data[k] != v {
			t.Errorf("data[%s] = %v, want %v", k, data[k], v)
		}
	}
	if m["subscription_id"] != "sub_1" || m["position"] != float64(3) || m["kind"] != "blocker" ||
		m["type"] != blocker.RaisedType || m["subject"] != e.Subject || m["id"] != e.ID ||
		m["time"] != "2026-12-18T09:00:00Z" || m["actor"] != "agent:build-bot" {
		t.Errorf("envelope = %v", m)
	}
}

// A blocker raised with no deadline has none in its data.
func TestSubscribedBlockerWithoutADeadline(t *testing.T) {
	m := asJSON(t, deliveredOf("sub_1", "blocker", raisedEvent(t, buildBot, nil)))
	data, _ := m["data"].(map[string]any)
	if _, ok := data["deadline"]; ok || data["level"] != "C" {
		t.Errorf("data = %v, want a level and no deadline", data)
	}
}

// Session events carry the fields the board shows of a session, and not
// the owner, a person's id that agents do not need.
func TestSubscribedSessionEvents(t *testing.T) {
	for name, c := range map[string]struct {
		typ  string
		data map[string]any
		want map[string]any
	}{
		"registered": {agentsession.TypeRegistered,
			map[string]any{"session_id": "s1", "agent": "build-bot", "owner": "ops@example.test",
				"label": "release", "heartbeat_seconds": 10, "stale_at": "2026-12-18T09:00:30Z"},
			map[string]any{"session_id": "s1", "agent": "build-bot", "label": "release",
				"heartbeat_seconds": float64(10), "stale_at": "2026-12-18T09:00:30Z"}},
		"heartbeat": {agentsession.TypeHeartbeat,
			map[string]any{"session_id": "s1", "doing": "tests", "stale_at": "2026-12-18T09:00:40Z"},
			map[string]any{"session_id": "s1", "doing": "tests", "stale_at": "2026-12-18T09:00:40Z"}},
		"stale": {agentsession.TypeStale,
			map[string]any{"session_id": "s1", "stale_at": "2026-12-18T09:00:40Z"},
			map[string]any{"session_id": "s1", "stale_at": "2026-12-18T09:00:40Z"}},
	} {
		t.Run(name, func(t *testing.T) {
			m := asJSON(t, deliveredOf("sub_1", "agent", sessionEvent(t, c.typ, c.data)))
			data, _ := m["data"].(map[string]any)
			if len(data) != len(c.want) {
				t.Errorf("data = %v, want %v", data, c.want)
			}
			for k, v := range c.want {
				if data[k] != v {
					t.Errorf("data[%s] = %v, want %v", k, data[k], v)
				}
			}
		})
	}
}

// An event of a type this broker does not know, or whose data does not
// decode, reaches subscribers of its kind with its envelope and no data:
// a field is sent only once it is known to be safe to send.
func TestSubscribedUnknownEventsCarryNoData(t *testing.T) {
	for name, e := range map[string]eventlog.Event{
		"unknown type": sessionEvent(t, "dev.dispatchyard.agent.session.renamed", map[string]any{"secret": "x"}),
		"undecodable": func() eventlog.Event {
			e := sessionEvent(t, agentsession.TypeStale, nil)
			e.Data = []byte("{")
			return e
		}(),
		"blocker change": sessionEvent(t, "dev.dispatchyard.blocker.reworded", map[string]any{"question": "x"}),
	} {
		t.Run(name, func(t *testing.T) {
			m := asJSON(t, deliveredOf("sub_1", "agent", e))
			if _, ok := m["data"]; ok {
				t.Errorf("an event of an unknown shape has data: %v", m)
			}
			if m["type"] != e.Type || m["position"] != float64(7) {
				t.Errorf("envelope = %v", m)
			}
		})
	}
}

// Each kind is the events whose type starts with its prefix, and no other
// events: not the sealing keys' events, nor a type that only looks alike.
func TestKindOfEventTypes(t *testing.T) {
	for typ, want := range map[string]string{
		agentsession.TypeRegistered:              "agent",
		agentsession.TypeHeartbeat:               "agent",
		agentsession.TypeStale:                   "agent",
		blocker.RaisedType:                       "blocker",
		"dev.dispatchyard.answer.given":          "answer",
		"dev.dispatchyard.sealing.key_destroyed": "",
		"dev.dispatchyard.agentx.session":        "",
		"dev.dispatchyard.blocker":               "",
		"com.example.agent.session.registered":   "",
	} {
		if got := kindOf(typ); got != want {
			t.Errorf("kindOf(%q) = %q, want %q", typ, got, want)
		}
	}
}
