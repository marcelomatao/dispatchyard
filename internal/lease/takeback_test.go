package lease

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/resource"
	"github.com/marcelomatao/dispatchyard/internal/store/memory"
)

// onMachines returns a service on a new log, its clock, the log,
// build-bot's holder, and three running leases granted in turn: two on
// builder-1, then one on builder-2.
func onMachines(t *testing.T) (*Service, *testClock, *memory.Store, Holder, []Lease) {
	t.Helper()
	clock := &testClock{now: t0}
	store := memory.New()
	h := session(t, store, clock, "build-bot")
	svc := NewService(store, Options{Clock: clock.Now})
	var out []Lease
	for _, m := range []string{"builder-1", "builder-1", "builder-2"} {
		l, err := svc.Request(t.Context(), h, testStep(), Amounts{})
		if err != nil {
			t.Fatal(err)
		}
		clock.Advance(time.Second)
		if _, err := svc.Grant(t.Context(), acme, l.ID, m, ""); err != nil {
			t.Fatal(err)
		}
		if l, err = svc.Start(t.Context(), acme, "node:"+m, l.ID); err != nil {
			t.Fatal(err)
		}
		out = append(out, l)
	}
	return svc, clock, store, h, out
}

func report(t *testing.T, store *memory.Store, clock *testClock, name string, free uint64) {
	t.Helper()
	if err := resource.NewService(store, clock.Now).ReportMachine(t.Context(), acme, "node:"+name, resource.Machine{
		Name: name, Memory: resource.Amount{Total: 100, Free: free}, Disk: resource.Amount{Total: 100, Free: 100},
	}); err != nil {
		t.Fatal(err)
	}
}

func takeBack(t *testing.T, svc *Service, want int) {
	t.Helper()
	if n, err := svc.TakeBack(t.Context(), acme); err != nil || n != want {
		t.Errorf("took back %d leases, %v; want %d", n, err, want)
	}
}

// When a machine gets tight, its owner is told about the lease granted
// last on it, one lease at a time, and the step keeps its room until the
// agent or the owner releases it. Machines that are not tight lose none.
func TestTakeBackFromATightMachine(t *testing.T) {
	svc, clock, store, h, ls := onMachines(t)
	report(t, store, clock, "builder-1", 50)
	report(t, store, clock, "builder-2", 5)
	takeBack(t, svc, 1) // builder-2's only lease
	report(t, store, clock, "builder-1", 5)
	takeBack(t, svc, 1)
	if got := lease(t, svc, ls[1].ID); got.State != TakenBack || got.Reason != ReasonTight || !got.State.HoldsRoom() {
		t.Errorf("builder-1's last lease is %+v; want taken back, still holding its room", got)
	}
	if got := lease(t, svc, ls[0].ID); got.State != Running {
		t.Errorf("builder-1's first lease is %s; want it running while the last one is asked", got.State)
	}
	clock.Advance(time.Hour)
	takeBack(t, svc, 0)
	if got := lease(t, svc, ls[1].ID); got.State != TakenBack {
		t.Errorf("an hour on, the taken back lease is %s; want it held until someone releases it", got.State)
	}
	if _, err := svc.Release(t.Context(), h, ls[1].ID, Amounts{}, Change{}); err != nil {
		t.Fatal(err)
	}
	takeBack(t, svc, 1)
	report(t, store, clock, "builder-1", 50)
	if _, err := svc.Release(t.Context(), h, ls[0].ID, Amounts{}, Change{}); err != nil {
		t.Fatal(err)
	}
	takeBack(t, svc, 0)
}

// The broker never stops a step: taking back records only taken_back
// events, by the broker, and the service has no call that stops one.
func TestTakeBackSendsNoStop(t *testing.T) {
	svc, clock, store, _, _ := onMachines(t)
	before, err := store.Head(t.Context(), acme)
	if err != nil {
		t.Fatal(err)
	}
	report(t, store, clock, "builder-1", 5)
	report(t, store, clock, "builder-2", 5)
	takeBack(t, svc, 2)
	events, err := store.Read(t.Context(), acme, before.Seq+1, 100)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range events {
		if strings.HasPrefix(e.Type, "dev.dispatchyard.lease.") && (e.Type != TypeTakenBack || e.Actor != brokerActor) {
			t.Errorf("taking back recorded %s by %s; want only taken_back by the broker", e.Type, e.Actor)
		}
	}
	st := reflect.TypeOf(svc)
	for i := range st.NumMethod() {
		name := strings.ToLower(st.Method(i).Name)
		for _, word := range []string{"stop", "kill", "cancel", "signal", "terminate"} {
			if strings.Contains(name, word) {
				t.Errorf("the lease service has %s, a call that could stop a step", st.Method(i).Name)
			}
		}
	}
}
