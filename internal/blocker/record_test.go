package blocker

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
)

// A blocker split into its clear and sealed fields, encoded and decoded,
// joins back into the same blocker.
func TestRecordFieldsRoundTrip(t *testing.T) {
	for name, b := range map[string]Blocker{
		"every field": {
			ID: "blk_1", Customer: "acme", Agent: "builder", SessionID: "s1", Level: LevelB,
			RaisedAt: testNow, Deadline: testNow.Add(time.Hour),
			Question: "q", Options: []string{"a", "b"}, HoldsUp: "h",
			Evidence: []Evidence{{SeenAt: testNow.Add(-time.Second), Text: "t", Source: "src"}, {SeenAt: testNow, Text: "u"}},
		},
		"required fields only": {
			ID: "blk_2", Customer: "acme", Agent: "builder", SessionID: "s1", Level: LevelD,
			RaisedAt: testNow, Question: "q", HoldsUp: "h",
		},
	} {
		t.Run(name, func(t *testing.T) {
			sealed, err := json.Marshal(sealedOf(b))
			if err != nil {
				t.Fatal(err)
			}
			data, err := json.Marshal(clearOf(b, []byte("opaque")))
			if err != nil {
				t.Fatal(err)
			}
			var c clearFields
			var s sealedFields
			if err := json.Unmarshal(data, &c); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(sealed, &s); err != nil {
				t.Fatal(err)
			}
			got, err := blockerOf(eventlog.Event{Customer: b.Customer, Time: b.RaisedAt}, c, s)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, b) {
				t.Errorf("got %+v\nwant %+v", got, b)
			}
		})
	}
}

// The sealed part holds every free-text field and the clear part none.
func TestRecordFieldsSplitTheText(t *testing.T) {
	b := Blocker{
		ID: "blk_1", Agent: "builder", SessionID: "s1", Level: LevelC, Question: "Q-TEXT",
		Options: []string{"O-TEXT-1", "O-TEXT-2"}, HoldsUp: "H-TEXT",
		Evidence: []Evidence{{SeenAt: testNow, Text: "E-TEXT", Source: "S-TEXT"}},
	}
	data, err := json.Marshal(clearOf(b, nil))
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := json.Marshal(sealedOf(b))
	if err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{"Q-TEXT", "O-TEXT-1", "O-TEXT-2", "H-TEXT", "E-TEXT", "S-TEXT"} {
		if contains(data, text) {
			t.Errorf("the clear fields hold %q: %s", text, data)
		}
		if !contains(sealed, text) {
			t.Errorf("the sealed fields lack %q: %s", text, sealed)
		}
	}
}

func TestRecordRefusesAnUnknownLevel(t *testing.T) {
	if _, err := blockerOf(eventlog.Event{}, clearFields{Level: "E"}, sealedFields{}); err == nil {
		t.Error("an unknown level decoded")
	}
}

func contains(b []byte, s string) bool { return strings.Contains(string(b), s) }
