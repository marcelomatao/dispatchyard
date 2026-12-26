package lease

import (
	"math"
	"testing"

	"github.com/marcelomatao/dispatchyard/internal/learned"
	"github.com/marcelomatao/dispatchyard/internal/resource"
	"github.com/marcelomatao/dispatchyard/internal/store/memory"
)

// A change far above what is usual for its class is marked for a person as
// it is claimed. A huge claim changes nothing else: the next step of the
// class gets the same room as before.
func TestAChangeFarAboveTheUsualIsForAPerson(t *testing.T) {
	store, clock := memory.New(), &testClock{now: t0}
	p := DefaultPolicy()
	p.LearnedSizes = []string{"test"}
	svc := NewService(store, Options{Clock: clock.Now, Policy: p})
	if err := resource.NewService(store, clock.Now).ReportMachine(t.Context(), acme, "node:big", resource.Machine{Name: "big",
		Memory: resource.Amount{Total: 1000 * gib, Free: 900 * gib}, Disk: resource.Amount{Total: 9000 * gib, Free: 8000 * gib}}); err != nil {
		t.Fatal(err)
	}
	h := session(t, store, clock, "build-bot")
	claim := func(c Change) Lease {
		t.Helper()
		l, err := svc.Request(t.Context(), h, testStep(), Amounts{})
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := svc.StartOn(t.Context(), acme, "big", l.ID, ""); err != nil {
			t.Fatal(err)
		}
		if l, err = svc.Release(t.Context(), h, l.ID, Amounts{}, c); err != nil {
			t.Fatal(err)
		}
		return l
	}
	lines := func(added, removed uint64) Change { return Change{LinesAdded: &added, LinesRemoved: &removed} }
	if l := claim(lines(1e6, 0)); l.OverUsual != 0 {
		t.Errorf("a large change with nothing learned is marked: %+v", l)
	}
	if _, err := learned.NewService(store, clock.Now).Put(t.Context(), acme, ChangesLoop, []learned.New{{Of: UsualOf(testStep()),
		Data: ChangeUsual{Median: 200, P95: 300}, Runs: 40}}); err != nil {
		t.Fatal(err)
	}
	unknown := lines(1e6, 0)
	unknown.LinesRemoved = nil
	for name, tc := range map[string]struct {
		change Change
		over   uint64
	}{
		"a usual one":              {lines(100, 100), 0},
		"over 95%, not twice":      {lines(200, 150), 0},
		"far above":                {lines(400, 100), 300},
		"the largest there can be": {lines(math.MaxUint64, math.MaxUint64), 300},
		"a count not known":        {unknown, 0},
	} {
		l := claim(tc.change)
		if l.OverUsual != tc.over {
			t.Errorf("%s: over %d, want %d", name, l.OverUsual, tc.over)
		}
		if l.Room != (Room{MemoryBytes: 4 * gib, DiskBytes: 5 * gib}) {
			t.Errorf("%s: a room of %+v, want the floor", name, l.Room)
		}
	}
	other := testStep()
	other.Kind, other.TaskClass = "model_call", "code-review"
	if got := UsualOf(other); got[1] != "code-review" {
		t.Errorf("a call's class: %v", got)
	}
}
