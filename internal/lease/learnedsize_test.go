package lease

import (
	"math"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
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

// A learned size that no reporting machine could take, even with nothing on
// it, is left aside: the step gets its kind's floor, or its estimate, and
// waits, if it must, for that much. One that a machine could take waits for
// that machine.
func TestALearnedSizeThatFitsNoMachine(t *testing.T) {
	policy := DefaultPolicy()
	policy.LearnedSizes = []string{"test"}
	store := memory.New()
	if _, err := learned.NewService(store, func() time.Time { return t0 }).Put(t.Context(), acme, SizesLoop,
		[]learned.New{{Of: SizeOf(testStep()), Data: Room{MemoryBytes: 12 * gib, DiskBytes: 5 * gib}, Runs: 12}}); err != nil {
		t.Fatal(err)
	}
	size, err := store.Read(t.Context(), acme, 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	const small, big = 13 * gib, 14 * gib // 12 GiB is over nine tenths of small, and under those of big
	floor := Room{MemoryBytes: 4 * gib, DiskBytes: 5 * gib}
	now := t0.Add(time.Hour)
	for name, tc := range map[string]struct {
		estimate Amounts
		machines []eventlog.Event
		want     decision
	}{
		"too large for the machine": {machines: []eventlog.Event{machineReport(t, "m", small, small, 100*gib, 200*gib, now)},
			want: decision{machine: "m", room: floor}},
		"with a larger estimate": {estimate: Amounts{MemoryBytes: 6 * gib},
			machines: []eventlog.Event{machineReport(t, "m", small, small, 100*gib, 200*gib, now)},
			want:     decision{machine: "m", room: Room{MemoryBytes: 6 * gib, DiskBytes: 5 * gib}}},
		"too little disk": {machines: []eventlog.Event{machineReport(t, "m", 60*gib, 64*gib, 5*gib, 5*gib, now)},
			want: decision{reason: "no machine has 4.0 GiB of memory and 5.0 GiB of disk free"}},
		"and the machine is busy": {machines: []eventlog.Event{machineReport(t, "m", 3*gib, small, 100*gib, 200*gib, now)},
			want: decision{reason: "no machine has 4.0 GiB of memory and 5.0 GiB of disk free"}},
		"the one that could take it is busy": {machines: []eventlog.Event{machineReport(t, "m", small, small, 100*gib, 200*gib, now),
			machineReport(t, "n", 6*gib, big, 100*gib, 200*gib, now)},
			want: decision{reason: "no machine has 12.0 GiB of memory and 5.0 GiB of disk free"}},
		"the one that could take it stopped": {machines: []eventlog.Event{machineReport(t, "n", big, big, 100*gib, 200*gib, t0),
			machineReport(t, "m", small, small, 100*gib, 200*gib, now)},
			want: decision{machine: "m", room: floor}},
		"the one that takes it": {machines: []eventlog.Event{machineReport(t, "m", big, big, 100*gib, 200*gib, now)},
			want: decision{machine: "m", room: Room{MemoryBytes: 12 * gib, DiskBytes: 5 * gib}}},
	} {
		t.Run(name, func(t *testing.T) {
			v := newView(policy)
			applyAll(t, v, append(tc.machines, size...))
			if got := v.admit(leaseFor(testStep(), tc.estimate), now); got != tc.want {
				t.Errorf("admit = %+v, want %+v", got, tc.want)
			}
		})
	}
}

// What a step could be given at most is the best of what each machine had
// free, the memory of its measured steps counted as free, to the line where
// it is eased.
func TestMostForAStep(t *testing.T) {
	v := NewView()
	if got := v.MostForAStep(); got.MemoryBytes < 1<<60 || got.DiskBytes < 1<<60 {
		t.Errorf("with no machine: %+v, want no limit", got)
	}
	applyAll(t, v, []eventlog.Event{
		machineReport(t, "memory", 20*gib, 64*gib, 10*gib, 100*gib, t0, resource.StepUse{LeaseID: "l1", MemoryBytes: 30 * gib}),
		machineReport(t, "disk", 4*gib, 32*gib, 90*gib, 100*gib, t0, resource.StepUse{LeaseID: "l2", MemoryBytes: 60 * gib}),
	})
	got := v.MostForAStep()
	if gotMem, gotDisk := float64(got.MemoryBytes)/gib, float64(got.DiskBytes)/gib; math.Abs(gotMem-37.2) > 0.01 || math.Abs(gotDisk-70) > 0.01 {
		t.Errorf("%.2f GiB and %.2f GiB, want 50 less a fifth of 64, and 90 less a fifth of 100", gotMem, gotDisk)
	}
}

func leaseFor(step Step, estimate Amounts) Lease {
	return Lease{ID: "new", Agent: "a", Step: step, Estimate: estimate, State: Requested}
}
