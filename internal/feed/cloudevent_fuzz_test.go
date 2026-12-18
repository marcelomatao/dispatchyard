package feed

import (
	"bytes"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/agentsession"
	"github.com/marcelomatao/dispatchyard/internal/blocker"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
)

// Whatever an event in the log holds, its CloudEvent encodes as JSON,
// carries data only for a known type and version, and never carries a
// field the feed does not allow, such as a blocker's sealed content.
func FuzzCloudEventOf(f *testing.F) {
	raised := raisedEventF(f)
	f.Add(raised.Type, raised.Data, raised.SchemaVersion, int64(0))
	for _, typ := range []string{agentsession.TypeRegistered, agentsession.TypeHeartbeat, agentsession.TypeStale,
		blocker.RaisedType, blocker.AnsweredType, "dev.dispatchyard.unknown"} {
		f.Add(typ, []byte(`{"session_id":"s1","agent":"a","label":"l","heartbeat_seconds":10,"stale_at":"x"}`),
			uint32(1), int64(0))
		f.Add(typ, []byte(`{"blocker_id":"b","sealed":"`+sealedMark+`","question":"`+questionMark+`"}`),
			uint32(1), int64(0))
		f.Add(typ, []byte(`{"heartbeat_seconds":1e400}`), uint32(1), int64(-62135596800-1))
		f.Add(typ, []byte(`[`+strings.Repeat("[", 5000)), uint32(2), int64(253402300800))
		f.Add(typ, []byte("\xff\xfe"), uint32(1), int64(0))
	}
	allowed := map[string][]string{
		agentsession.TypeRegistered: {"session_id", "agent", "label", "heartbeat_seconds", "stale_at"},
		agentsession.TypeHeartbeat:  {"session_id", "doing", "stale_at"},
		agentsession.TypeStale:      {"session_id", "stale_at"},
		blocker.RaisedType:          {"blocker_id", "session_id", "agent", "level", "deadline"},
	}
	f.Fuzz(func(t *testing.T, typ string, data []byte, version uint32, unix int64) {
		e := raised
		e.Type, e.Data, e.SchemaVersion = typ, data, version
		e.Time = time.Unix(unix, 0).UTC()
		b, err := json.Marshal(CloudEventOf(e))
		if err != nil {
			t.Fatalf("the CloudEvent of %q does not encode: %v", data, err)
		}
		var ce map[string]json.RawMessage
		if err := json.Unmarshal(b, &ce); err != nil {
			t.Fatalf("the CloudEvent is not a JSON object: %v\n%s", err, b)
		}
		raw, ok := ce["data"]
		if !ok {
			return
		}
		keys, known := allowed[typ]
		if !known || version != 1 {
			t.Fatalf("an event of type %q version %d carries data %s", typ, version, raw)
		}
		var got map[string]json.RawMessage
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatalf("the data is not a JSON object: %s", raw)
		}
		for k := range got {
			if !slices.Contains(keys, k) {
				t.Fatalf("the data of %q carries %q: %s", typ, k, raw)
			}
		}
		// The fuzzer may put the marks in an allowed field; the raised
		// event's own data holds them only in its sealed content.
		if bytes.Equal(data, raised.Data) &&
			(bytes.Contains(b, []byte(sealedMark)) || bytes.Contains(b, []byte(questionMark))) {
			t.Fatalf("the CloudEvent carries sealed content: %s", b)
		}
	})
}

// raisedEventF is raisedEvent for a fuzz target.
func raisedEventF(f *testing.F) eventlog.Event {
	f.Helper()
	in := blocker.NewIntake(fakeSealer{}, func() time.Time { return t0 })
	_, e, err := in.Raise(f.Context(), blocker.Caller{Agent: "build-bot", Customer: "acme"}, blocker.Input{
		SessionID: "s1", Question: questionMark + " ship it?", HoldsUp: "the release", Level: "C",
	})
	if err != nil {
		f.Fatal(err)
	}
	return e
}
