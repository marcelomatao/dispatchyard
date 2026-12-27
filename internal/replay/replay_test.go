package replay

import (
	"errors"
	"fmt"
	"math"
	"reflect"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/lease"
	"github.com/marcelomatao/dispatchyard/internal/replay/replaytest"
	"github.com/marcelomatao/dispatchyard/internal/store/memory"
)

const acme = "acme"

// A replay of a recorded log finds what the made-up work holds: steps need a
// quarter of their floor, one machine is twice as slow, the cheap model does
// as well, and half the tokens go unused. It leaves the log as it was.
func TestReplay(t *testing.T) {
	store := memory.New()
	replaytest.Record(t, store, acme, 400)
	before, err := store.Head(t.Context(), acme)
	if err != nil {
		t.Fatal(err)
	}
	r, err := Run(t.Context(), store, acme, Options{Policy: replaytest.Policy()})
	if err != nil {
		t.Fatal(err)
	}
	if after, err := store.Head(t.Context(), acme); err != nil || after != before {
		t.Errorf("the log changed: %v, %v, %v", before, after, err)
	}
	if again, err := Run(t.Context(), store, acme, Options{Policy: replaytest.Policy()}); err != nil || !reflect.DeepEqual(again, r) {
		t.Errorf("a second replay says otherwise: %v\n%+v\n%+v", err, again, r)
	}
	if r.Events != int(before.Seq) || r.To.Sub(r.From) < 60*time.Hour {
		t.Errorf("%d events from %v to %v", r.Events, r.From, r.To)
	}
	if len(r.Sizes) != 1 || r.Sizes[0].Kind != "test" || r.Sizes[0].Runs != 400 || r.Sizes[0].Unknown != 0 || r.Sizes[0].Fixed != (SizesSide{GiB: 4}) ||
		r.Sizes[0].Learned.GiB > 1.7 || r.Sizes[0].Learned.Over > 0 {
		t.Errorf("sizes: %+v", r.Sizes)
	}
	if len(r.Places) != 1 {
		t.Fatalf("places: %+v", r.Places)
	}
	if p := r.Places[0]; p.Kind != "test" || p.Fixed.Runs != 400 || p.Learned.Runs < 150 || p.Learned.Runs > 250 ||
		p.Learned.Slowness > 0.8*p.Fixed.Slowness || p.Learned.Failed > 0.2 {
		t.Errorf("places: %+v", p)
	}
	if len(r.Models) != 1 {
		t.Fatalf("models: %+v", r.Models)
	}
	if m := r.Models[0]; m.Class != replaytest.Class || m.Fixed.Calls < Enough || m.Learned.Calls < Enough || m.Learned.CostEach > 0.95*m.Fixed.CostEach ||
		m.Learned.Succeeded < 0.85 {
		t.Errorf("models: %+v", m)
	}
	if len(r.Quotas) != 2 || r.Quotas[0].Resets < 10 || math.Abs(r.Quotas[0].Left-0.47) > 0.05 || r.Quotas[0].Off > 0.1 || r.Quotas[0].Forecasts == 0 {
		t.Errorf("quotas: %+v", r.Quotas)
	}
	if r.Waits.Calls != 67 || r.Waits.Held > 5 {
		t.Errorf("waits: %+v", r.Waits)
	}
	var found bool
	for _, c := range r.Changes {
		if c.Class == "test" {
			found = true
			if c.Repo != "shop" || c.Claimed != 400 || c.Marked < 8 || c.MarkedFailed != 1 || c.OthersFailed > 0.01 || c.Pairs != 399 || math.Abs(c.Memory) > 0.15 {
				t.Errorf("changes: %+v", c)
			}
		}
	}
	if !found {
		t.Errorf("no changes of tests: %+v", r.Changes)
	}
}

// The time of a run that failed, or that only its agent said had ended,
// tells nothing of a machine; the run counts for the share that failed.
func TestPlacesCountTheTimeThatTellsSomething(t *testing.T) {
	r, at := &run{judged: map[string]judged{}}, time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	var leases []lease.Lease
	add := func(machine string, took time.Duration, seen bool, outcome string) {
		l := lease.Lease{ID: fmt.Sprint(len(leases)), Machine: machine, Step: lease.Step{Kind: "test", Repo: "r", Command: "c"},
			StartedAt: at, EndedAt: at.Add(took), Outcome: outcome}
		if seen {
			l.EndSeenAt = l.EndedAt
		}
		leases = append(leases, l)
		r.judged[l.ID] = judged{fixed: lease.Would{Machine: "broken"}, learned: lease.Would{Machine: "works"}}
	}
	for range 5 {
		add("works", time.Minute, true, lease.Succeeded)
		add("works", time.Second, false, lease.Succeeded)
		add("broken", time.Second, true, lease.Failed)
	}
	want := Places{Kind: "test", Fixed: PlacesSide{Runs: 5, Failed: 1}, Learned: PlacesSide{Runs: 10, Timed: 5, Slowness: 1}}
	if got := r.places(leases); len(got) != 1 || got[0] != want {
		t.Errorf("places: %+v, want %+v", got, want)
	}
}

func TestReplayOfNothing(t *testing.T) {
	if _, err := Run(t.Context(), memory.New(), acme, Options{}); !errors.Is(err, ErrEmpty) {
		t.Errorf("an empty log: %v", err)
	}
}

func TestGoTogether(t *testing.T) {
	for name, tc := range map[string]struct {
		pairs [][2]float64
		want  float64
	}{
		"up":       {[][2]float64{{1, 10}, {2, 20}, {300, 21}}, 1},
		"down":     {[][2]float64{{1, 3}, {2, 2}, {3, 1}}, -1},
		"all same": {[][2]float64{{1, 3}, {1, 2}}, 0},
		"ties":     {[][2]float64{{1, 1}, {1, 1}, {2, 2}, {2, 2}}, 1},
	} {
		if got := goTogether(tc.pairs); math.Abs(got-tc.want) > 1e-9 {
			t.Errorf("%s: %v, want %v", name, got, tc.want)
		}
	}
}
