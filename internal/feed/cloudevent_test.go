package feed

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/marcelomatao/dispatchyard/internal/agentsession"
)

// cloudJSON returns CloudEventOf(e) as a JSON object, decoded back.
func cloudJSON(t *testing.T, ce CloudEvent) map[string]any {
	t.Helper()
	b, err := json.Marshal(ce)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestCloudEventOfASessionEvent(t *testing.T) {
	e := sessionEvent(t, agentsession.TypeHeartbeat, map[string]any{"session_id": "s1", "doing": "tests",
		"stale_at": "2026-12-18T09:01:30Z", "token": "SECRET"})
	e.Time = e.Time.Add(1500) // nanoseconds survive
	got := cloudJSON(t, CloudEventOf(e))
	want := map[string]any{
		"specversion": "1.0", "id": "evt1", "source": "/agent-sessions", "type": agentsession.TypeHeartbeat,
		"subject": "s1", "time": "2026-12-18T09:00:00.0000015Z", "datacontenttype": "application/json",
		"dycustomer": "acme", "dyseq": "7",
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %v, want %v", k, got[k], v)
		}
	}
	data, ok := got["data"].(map[string]any)
	if !ok || data["doing"] != "tests" || data["token"] != nil {
		t.Errorf("data = %v, want the heartbeat's allowlisted fields", got["data"])
	}
	if len(got) != len(want)+1 {
		t.Errorf("attributes = %v, want only %v and data", got, want)
	}
}

// A blocker's CloudEvent carries the allowlisted data only: nothing
// sealed, and no actor, which may name a person.
func TestCloudEventOfARaisedBlockerHasNoSealedContent(t *testing.T) {
	e := raisedEvent(t, nil)
	e.Seq = 3
	b, err := json.Marshal(CloudEventOf(e))
	if err != nil {
		t.Fatal(err)
	}
	for _, mark := range []string{sealedMark, questionMark, "evidence", "question", "actor", "agent:build-bot"} {
		if strings.Contains(string(b), mark) {
			t.Errorf("CloudEvent %s holds %q", b, mark)
		}
	}
}

// An event with no data the feed may send has no data attribute, and no
// subject when it has none.
func TestCloudEventWithoutDataOrSubject(t *testing.T) {
	e := sessionEvent(t, "dev.dispatchyard.answer.given", map[string]any{"text": "x"})
	e.Subject = ""
	got := cloudJSON(t, CloudEventOf(e))
	for _, k := range []string{"data", "subject"} {
		if _, ok := got[k]; ok {
			t.Errorf("%s is set: %v", k, got)
		}
	}
	if got["specversion"] != "1.0" || got["type"] != "dev.dispatchyard.answer.given" {
		t.Errorf("CloudEvent = %v", got)
	}
}
