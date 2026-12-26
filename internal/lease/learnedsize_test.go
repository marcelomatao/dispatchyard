package lease

import (
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/identity/role"
	"github.com/marcelomatao/dispatchyard/internal/learned"
	"github.com/marcelomatao/dispatchyard/internal/resource"
	"github.com/marcelomatao/dispatchyard/internal/store/memory"
)

// A learned size is the room of the steps it is about, only for the kinds
// of step whose learned sizes the policy uses, inside the bounds, and
// until it is rolled back. A grant holds the room it was made with, so a
// size learned later changes no step's cap under it.
func TestLearnedSizes(t *testing.T) {
	store, clock := memory.New(), &testClock{now: t0}
	policy := DefaultPolicy()
	policy.LearnedSizes = []string{"test"}
	svc := NewService(store, Options{Clock: clock.Now, Policy: policy})
	fixed := NewService(store, Options{Clock: clock.Now})
	machines, values := resource.NewService(store, clock.Now), learned.NewService(store, clock.Now)
	if err := machines.ReportMachine(t.Context(), acme, "node:builder-1", resource.Machine{Name: "builder-1",
		Memory: resource.Amount{Total: 256 * gib, Free: 250 * gib}, Disk: resource.Amount{Total: 5000 * gib, Free: 4900 * gib}}); err != nil {
		t.Fatal(err)
	}
	h := session(t, store, clock, "build-bot")
	room := func(s *Service, step Step, estimate Amounts) Room {
		t.Helper()
		l, err := s.Request(t.Context(), h, step, estimate)
		if err != nil || l.State != Granted {
			t.Fatalf("Request = %+v, %v", l, err)
		}
		if _, err := s.Start(t.Context(), acme, "machine:builder-1", l.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Release(t.Context(), h, l.ID, Amounts{}, Change{}); err != nil {
			t.Fatal(err)
		}
		clock.Advance(time.Second)
		return l.Room
	}
	n := 0
	learn := func(step Step, r Room) {
		t.Helper()
		if put, err := values.Put(t.Context(), acme, SizesLoop, []learned.New{{Of: SizeOf(step), Data: r, Runs: 12, After: n}}); err != nil || put != 1 {
			t.Fatalf("Put = %d, %v", put, err)
		}
		n++
	}
	floor, step := Room{MemoryBytes: 4 * gib, DiskBytes: 5 * gib}, testStep()
	if got := room(svc, step, Amounts{}); got != floor {
		t.Errorf("with nothing learned: %+v", got)
	}
	held, err := svc.Request(t.Context(), h, step, Amounts{})
	if err != nil {
		t.Fatal(err)
	}
	learn(step, Room{MemoryBytes: gib, DiskBytes: 6 * gib})
	if _, limit, err := svc.StartOn(t.Context(), acme, "builder-1", held.ID, ""); err != nil || limit.MemoryBytes != 4*gib {
		t.Errorf("a step granted before starts at %+v, %v; want the room it was granted", limit, err)
	}
	if got := room(svc, step, Amounts{}); got != (Room{MemoryBytes: gib, DiskBytes: 6 * gib}) {
		t.Errorf("with a learned size: %+v", got)
	}
	if got := room(svc, step, Amounts{MemoryBytes: 3 * gib}); got.MemoryBytes != 3*gib {
		t.Errorf("with a larger estimate: %+v", got)
	}
	other := step
	other.Command = "make race"
	if got := room(svc, other, Amounts{}); got != floor {
		t.Errorf("another command: %+v", got)
	}
	if got := room(fixed, step, Amounts{}); got != floor {
		t.Errorf("a policy that uses no learned sizes: %+v", got)
	}
	for _, tc := range []struct{ learned, want Room }{
		{Room{}, Room{MemoryBytes: gib / 2, DiskBytes: 5 * gib}},
		{Room{MemoryBytes: 1 << 50, DiskBytes: 1 << 50}, Room{MemoryBytes: 16 * gib, DiskBytes: 20 * gib}},
	} {
		learn(step, tc.learned)
		if got := room(svc, step, Amounts{}); got != tc.want {
			t.Errorf("learned %+v: %+v, want %+v", tc.learned, got, tc.want)
		}
	}
	admin := role.NewIdentity("root@example.test", role.LevelD, role.Admin)
	for ; n > 0; n-- {
		if err := values.RollBack(t.Context(), admin, acme, SizesLoop, SizeOf(step), n); err != nil {
			t.Fatal(err)
		}
	}
	if got := room(svc, step, Amounts{}); got != floor {
		t.Errorf("with every version rolled back: %+v", got)
	}
}
