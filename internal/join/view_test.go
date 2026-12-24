package join

import (
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
)

// The view refuses a log that disagrees with itself: a code made twice, a
// machine joined with a code it did not have or twice with one code, and
// a renewal for a machine that never joined.
func TestViewRefusesALogThatDisagrees(t *testing.T) {
	at := time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC)
	made := newEvent("acme", "user:ana", TypeCodeMade, "builder-1", at, codeData{CodeHash: "h1", Machine: "builder-1", ExpiresAt: at.Add(time.Minute)})
	joined := newEvent("acme", brokerActor, TypeJoined, "builder-1", at, certData{CodeHash: "h1", Machine: "builder-1", Serial: "1", NotAfter: at.Add(time.Hour)})
	node := func(cluster, name string) eventlog.Event {
		return newEvent("acme", brokerActor, TypeNodeJoined, name, at,
			nodeData{Cluster: cluster, PodUID: "p1", Machine: name, Serial: "1", NotAfter: at.Add(time.Hour)})
	}
	cases := map[string][]eventlog.Event{
		"a code made twice":        {made, made},
		"joined with no code":      {joined},
		"joined twice with a code": {made, joined, joined},
		"joined as another machine": {made, newEvent("acme", brokerActor, TypeJoined, "builder-2", at,
			certData{CodeHash: "h1", Machine: "builder-2", Serial: "1", NotAfter: at})},
		"a node of no cluster":    {node("", "node-1")},
		"a node taking a machine": {made, joined, node("east", "builder-1")},
		"a node taking another's": {node("east", "node-1"), node("west", "node-1")},
		"renewed, never joined":   {newEvent("acme", "machine:x", TypeRenewed, "x", at, certData{Machine: "x", Serial: "2", NotAfter: at})},
	}
	for name, events := range cases {
		v := NewView()
		var err error
		for _, e := range events {
			if err = v.Apply(e); err != nil {
				break
			}
		}
		if err == nil {
			t.Errorf("%s: the view took it", name)
		}
	}
	v := NewView()
	for _, e := range []eventlog.Event{made, joined} {
		if err := v.Apply(e); err != nil {
			t.Fatal(err)
		}
	}
	b, err := v.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	r := NewView()
	if err := r.Restore(b); err != nil {
		t.Fatal(err)
	}
	if c, ok := r.Code("h1"); !ok || !c.Used {
		t.Errorf("restored code %+v, %v", c, ok)
	}
	if m, ok := r.Machine("builder-1"); !ok || m.Serial != "1" {
		t.Errorf("restored machine %+v, %v", m, ok)
	}
}
