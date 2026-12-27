package lease

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/learned"
)

// learnedOf is the first version of what loop learned of of, put at at.
func learnedOf(t *testing.T, loop string, of []string, data any, at time.Time) eventlog.Event {
	t.Helper()
	b, err := json.Marshal(map[string]any{"of": of, "version": 1, "value": data, "runs": 10})
	if err != nil {
		t.Fatal(err)
	}
	return eventlog.Event{Type: learned.LearnedType, Subject: loop, Actor: "broker", Time: at, Data: b, SchemaVersion: 1}
}

// Among the machines with room, a step goes to one within a tenth of the
// cheapest, and of those to the one with the most memory left. A machine
// that fails more costs more.
func TestAdmitPrefersTheMachinesThatRunItBest(t *testing.T) {
	for name, tc := range map[string]struct {
		paces map[string]Pace
		age   time.Duration
		want  string
	}{
		"nothing learned":     {nil, 0, "c"},
		"one is fast":         {map[string]Pace{"a": {Slowness: 0.5}}, 0, "a"},
		"nearly as fast":      {map[string]Pace{"a": {Slowness: 0.5}, "b": {Slowness: 0.54}}, 0, "b"},
		"fast, but it fails":  {map[string]Pace{"a": {Slowness: 0.8, Failed: 0.5}}, 0, "c"},
		"slow ones avoided":   {map[string]Pace{"c": {Slowness: 2}}, 0, "b"},
		"a machine that ends": {map[string]Pace{"a": {Slowness: 0.5, Failed: 1}}, 0, "c"},
		"learned a week ago":  {map[string]Pace{"a": {Slowness: 0.5}}, PaceLasts + time.Second, "c"},
		"last ran a week ago": {map[string]Pace{"a": {Slowness: 0.5, LastRun: t0.Add(-PaceLasts - time.Second)}}, 0, "c"},
		"last ran in a week":  {map[string]Pace{"a": {Slowness: 0.5, LastRun: t0.Add(-PaceLasts)}}, 0, "a"},
	} {
		for _, used := range []bool{true, false} {
			p := DefaultPolicy()
			if used {
				p.LearnedPlacement = []string{"test"}
			}
			v := newView(p)
			for m, free := range map[string]uint64{"a": 40 * gib, "b": 50 * gib, "c": 60 * gib} {
				applyAll(t, v, []eventlog.Event{machineReport(t, m, free, 100*gib, 900*gib, 1000*gib, t0)})
			}
			for m, pace := range tc.paces {
				applyAll(t, v, []eventlog.Event{learnedOf(t, PlacementLoop, PaceOf(m, "test"), pace, t0.Add(-tc.age))})
			}
			want := tc.want
			if !used {
				want = "c"
			}
			if d := v.admit(leaseOf("l", "x", "test", Amounts{}), t0); d.machine != want {
				t.Errorf("%s, used %v: %q, want %q", name, used, d.machine, want)
			}
		}
	}
}
