package lease

import (
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/learned"
	"github.com/marcelomatao/dispatchyard/internal/resource"
	"github.com/marcelomatao/dispatchyard/internal/store/memory"
)

// Would answers as admission does for a lease that waits, and grants
// nothing. A lease that was granted has no such answer.
func TestWould(t *testing.T) {
	store, clock := memory.New(), &testClock{now: t0}
	p := DefaultPolicy()
	p.LearnedSizes = []string{"test"}
	svc := NewService(store, Options{Clock: clock.Now, Policy: p})
	h := session(t, store, clock, "build-bot")
	waits, err := svc.Request(t.Context(), h, testStep(), Amounts{})
	if err != nil || waits.State != Queued {
		t.Fatalf("Request with no machine = %+v, %v", waits, err)
	}
	would := func(id string) (w Would, ok bool) {
		t.Helper()
		if err := svc.Read(t.Context(), acme, func(v *View) { w, ok = v.Would(id, clock.Now()) }); err != nil {
			t.Fatal(err)
		}
		return w, ok
	}
	floor := Room{MemoryBytes: 4 * gib, DiskBytes: 5 * gib}
	if w, ok := would(waits.ID); !ok || w != (Would{Size: floor}) {
		t.Errorf("with no machine: %+v, %v", w, ok)
	}
	if err := resource.NewService(store, clock.Now).ReportMachine(t.Context(), acme, "node:big", resource.Machine{Name: "big",
		Memory: resource.Amount{Total: 100 * gib, Free: 90 * gib}, Disk: resource.Amount{Total: 900 * gib, Free: 800 * gib}}); err != nil {
		t.Fatal(err)
	}
	small := Room{MemoryBytes: gib, DiskBytes: 5 * gib}
	if _, err := learned.NewService(store, clock.Now).Put(t.Context(), acme, SizesLoop, []learned.New{{Of: SizeOf(testStep()), Data: small, Runs: 40}}); err != nil {
		t.Fatal(err)
	}
	if w, ok := would(waits.ID); !ok || w != (Would{Machine: "big", Size: small}) {
		t.Errorf("with a machine and a learned size: %+v, %v", w, ok)
	}
	if _, err := svc.Grant(t.Context(), acme, waits.ID, "big", ""); err != nil {
		t.Fatal(err)
	}
	if w, ok := would(waits.ID); ok {
		t.Errorf("a granted lease would get %+v", w)
	}
	if w, ok := would("no-such-lease"); ok {
		t.Errorf("no lease would get %+v", w)
	}
}

// The forecast is what is left of a quota at its learned rate, and none
// without one.
func TestForecast(t *testing.T) {
	store, clock := memory.New(), &testClock{now: t0}
	svc := NewService(store, Options{Clock: clock.Now})
	q := resource.Quota{Name: "tokens", Limit: 1000, Used: 200, ResetsAt: t0.Add(3 * time.Hour)}
	forecast := func(q resource.Quota) (left float64, ok bool) {
		t.Helper()
		if err := svc.Read(t.Context(), acme, func(v *View) { left, ok = v.Forecast("claude", q, t0) }); err != nil {
			t.Fatal(err)
		}
		return left, ok
	}
	if left, ok := forecast(q); ok {
		t.Errorf("a forecast of %v from nothing", left)
	}
	if _, err := learned.NewService(store, clock.Now).Put(t.Context(), acme, QuotaLoop, []learned.New{{Of: RateOf("claude", "tokens"), Data: Rate{AnHour: 100}, Runs: 20}}); err != nil {
		t.Fatal(err)
	}
	if left, ok := forecast(q); !ok || left != 0.5 {
		t.Errorf("forecast = %v, %v, want half", left, ok)
	}
	if left, ok := forecast(resource.Quota{Name: "tokens", ResetsAt: q.ResetsAt}); ok {
		t.Errorf("a forecast of %v for a quota with no limit", left)
	}
}
