package lease

import (
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
)

const acme eventlog.CustomerID = "acme"

var t0 = time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC)

func buildBot() Holder {
	return Holder{Customer: acme, SessionID: "s1", Agent: "build-bot", Owner: "ops"}
}

func testStep() Step { return Step{Kind: "test", Repo: "dispatchyard", Command: "make check"} }

// The data of each event is the documented JSON, which other readers of
// the log rely on, and each event is one the log takes.
func TestEventDataIsTheDocumentedJSON(t *testing.T) {
	tests := map[string]struct {
		e     eventlog.Event
		actor string
		want  string
	}{
		TypeRequested: {requested(buildBot(), "l1", testStep(), Amounts{MemoryBytes: 4096, Tokens: 10}, "", t0), "agent:build-bot",
			`{"lease_id":"l1","session_id":"s1","agent":"build-bot","owner":"ops",` +
				`"step":{"kind":"test","repo":"dispatchyard","command":"make check"},` +
				`"estimate":{"memory_bytes":4096,"disk_bytes":0,"cpu_millis":0,"tokens":10}}`},
		TypeQueued: {queued(acme, "l1", "no machine has room", t0), "broker",
			`{"lease_id":"l1","reason":"no machine has room"}`},
		TypeGranted: {granted(acme, "l1", decision{machine: "builder-1", room: Room{MemoryBytes: 4096, DiskBytes: 8192}}, t0.Add(time.Minute), t0), "broker",
			`{"lease_id":"l1","machine":"builder-1","account":"","lapses_at":"2026-12-22T09:01:00Z","room":{"memory_bytes":4096,"disk_bytes":8192}}`},
		TypeStarted: {started(acme, "node:builder-1", "l1", t0), "node:builder-1", `{"lease_id":"l1"}`},
		TypeReleased: {released(acme, "agent:build-bot", "l1", ReasonReleased, Amounts{MemoryBytes: 2048}, t0), "agent:build-bot",
			`{"lease_id":"l1","reason":"released","used":{"memory_bytes":2048,"disk_bytes":0,"cpu_millis":0,"tokens":0}}`},
		TypeTakenBack: {takenBack(acme, "l1", "builder-1 is tight on memory", t0), "broker",
			`{"lease_id":"l1","reason":"builder-1 is tight on memory"}`},
		TypeOutcome: {outcomeOf(acme, "runner:ssh", "l1", Failed, t0), "runner:ssh", `{"lease_id":"l1","outcome":"failed"}`},
		TypeChangeClaimed: {changeClaimed(acme, "agent:build-bot", "l1", Change{Commits: count(1)}, 300, t0), "agent:build-bot",
			`{"lease_id":"l1","change":{"commits":1},"over_usual":300}`},
		TypeMeasured: {measured(acme, "builder-1", "l1", 4096, true /* withoutCaches */, t0), "machine:builder-1",
			`{"lease_id":"l1","machine":"builder-1","peak_memory_bytes":4096,"without_caches":true}`},
	}
	for typ, tc := range tests {
		if tc.e.Type != typ {
			t.Errorf("%s: type %s", typ, tc.e.Type)
		}
		if string(tc.e.Data) != tc.want {
			t.Errorf("%s data\n got %s\nwant %s", typ, tc.e.Data, tc.want)
		}
		if err := tc.e.Validate(); err != nil {
			t.Errorf("%s: %v", typ, err)
		}
		if tc.e.Customer != acme || tc.e.Subject != "l1" || tc.e.Actor != tc.actor || tc.e.SchemaVersion != 1 {
			t.Errorf("%s: customer %q, subject %q, actor %q, schema %d", typ, tc.e.Customer, tc.e.Subject, tc.e.Actor, tc.e.SchemaVersion)
		}
	}
}
