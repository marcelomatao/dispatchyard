package learning

import (
	"encoding/json"
	"math"
	"slices"
	"testing"

	"github.com/marcelomatao/dispatchyard/internal/learned"
	"github.com/marcelomatao/dispatchyard/internal/lease"
)

// What is usual for a class is learned from twenty claimed changes on, with
// how many lines each accepted one took, and one odd claim moves neither
// the median nor what 95% stay within.
func TestUsualChanges(t *testing.T) {
	b := newBroker(t)
	loop := &Changes{leases: b.leases, values: b.values}
	claim := func(lines uint64, outcome string) {
		t.Helper()
		l, err := b.leases.Request(t.Context(), b.holder, check, lease.Amounts{})
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := b.leases.StartOn(t.Context(), acme, "big", l.ID, ""); err != nil {
			t.Fatal(err)
		}
		if _, err := b.leases.Outcome(t.Context(), b.holder, l.ID, outcome); err != nil {
			t.Fatal(err)
		}
		removed := uint64(0)
		if _, err := b.leases.Release(t.Context(), b.holder, l.ID, lease.Amounts{}, lease.Change{LinesAdded: &lines, LinesRemoved: &removed}); err != nil {
			t.Fatal(err)
		}
	}
	learn := func() int {
		t.Helper()
		n, err := loop.Learn(t.Context(), acme)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	for i := range uint64(changesLeast - 1) {
		claim(100+i, lease.Succeeded)
	}
	if n := learn(); n != 0 {
		t.Errorf("%d learned from %d changes", n, changesLeast-1)
	}
	claim(300, lease.Failed)
	if n := learn(); n != 1 {
		t.Fatalf("%d learned from %d changes, want 1", n, changesLeast)
	}
	usual := func() (u lease.ChangeUsual) {
		t.Helper()
		if err := b.values.Read(t.Context(), acme, func(v *learned.View) {
			l, _ := v.Of(lease.ChangesLoop, lease.UsualOf(check)...)
			now, _ := l.Now()
			if err := json.Unmarshal(now.Data, &u); err != nil {
				t.Error(err)
			}
		}); err != nil {
			t.Fatal(err)
		}
		return u
	}
	if u := usual(); u != (lease.ChangeUsual{Median: 110, P95: 118, PerAccepted: 109}) {
		t.Errorf("the usual change: %+v", u)
	}
	for range 20 {
		claim(110, lease.Failed)
	}
	claim(1e9, lease.Failed)
	if n := learn(); n != 0 {
		t.Errorf("one odd claim changed what is usual: %+v", usual())
	}
}

// Sizes as large as a number can be are learned as that, never as less.
func TestTheLargestChanges(t *testing.T) {
	cs := slices.Repeat([]change{{lines: math.MaxUint64, accepted: true}}, changesLeast)
	if u := usual(cs); u != (lease.ChangeUsual{Median: math.MaxUint64, P95: math.MaxUint64, PerAccepted: math.MaxUint64}) {
		t.Errorf("the usual change: %+v", u)
	}
}
