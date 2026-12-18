//go:build integration

package feed

import (
	"bytes"
	"encoding/json"
	"flag"
	"os"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/agentsession"
	"github.com/marcelomatao/dispatchyard/internal/blocker"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
)

var update = flag.Bool("update", false, "rewrite testdata/cloudevents.golden.json")

const goldenFile = "testdata/cloudevents.golden.json"

// goldenEvents are one event of every type the event stream sends data
// for, and one it sends none for, each with fields in its data that are
// not on the allowlist, as the log could hold them.
func goldenEvents(t *testing.T) []eventlog.Event {
	t.Helper()
	at := time.Date(2026, 12, 18, 9, 0, 0, 123456789, time.UTC)
	event := func(seq uint64, source, typ, subject string, data map[string]any) eventlog.Event {
		b, err := json.Marshal(data)
		if err != nil {
			t.Fatal(err)
		}
		return eventlog.Event{
			ID: "evt_golden_" + string(rune('a'+seq-1)), Source: source, Type: typ, Subject: subject,
			Time: at.Add(time.Duration(seq) * time.Second), DataContentType: "application/json", Data: b,
			Customer: "acme", Actor: "agent:build-bot", Seq: seq, SchemaVersion: 1,
		}
	}
	return []eventlog.Event{
		event(1, "/agent-sessions", agentsession.TypeRegistered, "ses_1", map[string]any{
			"session_id": "ses_1", "agent": "build-bot", "label": "nightly build", "heartbeat_seconds": 30,
			"stale_at": "2026-12-18T09:01:31Z", "owner": "not sent",
		}),
		event(2, "/agent-sessions", agentsession.TypeHeartbeat, "ses_1", map[string]any{
			"session_id": "ses_1", "doing": "running the tests", "stale_at": "2026-12-18T09:02:02Z",
		}),
		event(3, "/blocker", blocker.RaisedType, "blk_1", map[string]any{
			"blocker_id": "blk_1", "session_id": "ses_1", "agent": "build-bot", "level": "C",
			"deadline": "2026-12-18T10:00:00Z", "evidence_seen_at": []string{"2026-12-18T08:59:00Z"},
			"sealed": "Q0lQSEVSVEVYVA==",
		}),
		event(4, "/blocker", blocker.AnsweredType, "blk_1", map[string]any{
			"blocker_id": "blk_1", "token": "not sent",
		}),
		event(5, "/agent-sessions", agentsession.TypeStale, "ses_1", map[string]any{
			"session_id": "ses_1", "stale_at": "2026-12-18T09:02:32Z",
		}),
	}
}

// TestIntegrationCloudEventsGolden fixes the CloudEvents the event stream
// sends: a change to the golden file is a change to the stream's
// contract. Rewrite it with go test -tags=integration ./internal/feed -update.
func TestIntegrationCloudEventsGolden(t *testing.T) {
	var ces []CloudEvent
	for _, e := range goldenEvents(t) {
		ces = append(ces, CloudEventOf(e))
	}
	got, err := json.MarshalIndent(ces, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	got = append(got, '\n')
	if *update {
		if err := os.WriteFile(goldenFile, got, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(goldenFile)
	if err != nil {
		t.Fatalf("%v (rewrite it with -update)", err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("the CloudEvents changed; if that is meant, rewrite %s with -update and say so in the commit.\n"+
			"got:\n%s", goldenFile, got)
	}
}
