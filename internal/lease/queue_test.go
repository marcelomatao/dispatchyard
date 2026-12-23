package lease

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/resource"
	"github.com/marcelomatao/dispatchyard/internal/store/memory"
)

// oneAtATime returns a service whose customer holds one lease at a time,
// on a machine with room for many, with build-bot's session.
func oneAtATime(t *testing.T) (*Service, *testClock, Holder) {
	t.Helper()
	store := memory.New()
	clock := &testClock{now: t0}
	p := DefaultPolicy()
	p.PerAgent, p.PerCustomer = 1, 1
	svc := NewService(store, Options{Clock: clock.Now, Policy: p})
	if err := resource.NewService(store, clock.Now).ReportMachine(t.Context(), acme, "node:builder-1", resource.Machine{
		Name: "builder-1", Memory: resource.Amount{Total: 256 * gib, Free: 200 * gib},
		Disk: resource.Amount{Total: 1000 * gib, Free: 900 * gib},
	}); err != nil {
		t.Fatal(err)
	}
	return svc, clock, session(t, store, clock, "build-bot")
}

func urgent(u string) Step {
	s := testStep()
	s.Urgency = u
	return s
}

func ids(ls []Lease) []string {
	out := make([]string, len(ls))
	for i, l := range ls {
		out[i] = l.ID
	}
	return out
}

// The queue orders steps by level of urgency, then by age; each step's
// place is its place in that order, and a release lets the first one in.
func TestQueueOrdersByUrgencyThenAge(t *testing.T) {
	svc, clock, h := oneAtATime(t)
	ctx := t.Context()
	holder, err := svc.Request(ctx, h, testStep(), Amounts{})
	if err != nil || holder.State != Granted {
		t.Fatalf("the first step: %+v, %v; want granted", holder, err)
	}
	byUrgency := map[string][]string{}
	var asked []string
	for _, u := range []string{UrgencyLow, UrgencyNormal, UrgencyHigh, "", UrgencyHigh, UrgencyLow} {
		clock.Advance(time.Second)
		l, err := svc.Request(ctx, h, urgent(u), Amounts{})
		if err != nil || l.State != Queued {
			t.Fatalf("a %q step: %+v, %v; want queued", u, l, err)
		}
		byUrgency[cmpUrgency(u)] = append(byUrgency[cmpUrgency(u)], l.ID)
		asked = append(asked, l.ID)
	}
	want := slices.Concat(byUrgency[UrgencyHigh], byUrgency[UrgencyNormal], byUrgency[UrgencyLow])
	var queue []Lease
	var places []int
	read := func() {
		t.Helper()
		if err := svc.Read(ctx, acme, func(v *View) {
			queue, places = v.Queue(), nil
			for _, id := range asked {
				places = append(places, v.Place(id))
			}
		}); err != nil {
			t.Fatal(err)
		}
	}
	read()
	if !slices.Equal(ids(queue), want) {
		t.Fatalf("the queue: %v, want %v", ids(queue), want)
	}
	// Asked low, normal, high, normal, high, low: places 5, 3, 1, 4, 2, 6.
	if !slices.Equal(places, []int{5, 3, 1, 4, 2, 6}) {
		t.Errorf("places %v, want [5 3 1 4 2 6]", places)
	}

	if n, err := svc.Admit(ctx, acme); err != nil || n != 0 {
		t.Errorf("admit with no room: %d, %v", n, err)
	}
	if _, err := svc.Release(ctx, h, holder.ID, Amounts{}, Change{}); err != nil {
		t.Fatal(err)
	}
	if n, err := svc.Admit(ctx, acme); err != nil || n != 1 {
		t.Fatalf("admit after a release: %d, %v; want 1", n, err)
	}
	read()
	if !slices.Equal(ids(queue), want[1:]) || !slices.Equal(places, []int{4, 2, 0, 3, 1, 5}) {
		t.Errorf("after the first got room: queue %v, places %v; want %v and [4 2 0 3 1 5]", ids(queue), places, want[1:])
	}
}

func cmpUrgency(u string) string {
	if u == "" {
		return UrgencyNormal
	}
	return u
}

// A new step waits behind the queued steps as urgent as it or more, even
// when there is room, and says how many; a more urgent one goes first.
func TestRequestWaitsBehindTheQueue(t *testing.T) {
	svc, clock, h := oneAtATime(t)
	ctx := t.Context()
	first, _ := svc.Request(ctx, h, testStep(), Amounts{})
	clock.Advance(time.Second)
	waiting, _ := svc.Request(ctx, h, testStep(), Amounts{})
	if _, err := svc.Release(ctx, h, first.ID, Amounts{}, Change{}); err != nil {
		t.Fatal(err)
	}
	clock.Advance(time.Second)
	// There is room now, but the waiting step is ahead.
	l, err := svc.Request(ctx, h, testStep(), Amounts{})
	if err != nil || l.State != Queued || l.Reason != "1 step is ahead of it in the queue" {
		t.Fatalf("behind one step: %+v, %v", l, err)
	}
	high, err := svc.Request(ctx, h, urgent(UrgencyHigh), Amounts{})
	if err != nil || high.State != Granted {
		t.Fatalf("a more urgent step, with room: %+v, %v; want granted", high, err)
	}
	var place int
	if err := svc.Read(ctx, acme, func(v *View) { place = v.Place(waiting.ID) }); err != nil || place != 1 {
		t.Errorf("the waiting step's place: %d, %v; want 1", place, err)
	}
	if _, err := svc.Request(ctx, h, urgent("now"), Amounts{}); !errors.Is(err, ErrInvalid) {
		t.Errorf("an unknown urgency: %v, want ErrInvalid", err)
	}
}

// Admission goes down the queue: a step further back that has room goes
// before one ahead of it that has none.
func TestAdmitPassesAStepThatDoesNotFit(t *testing.T) {
	store := memory.New()
	clock := &testClock{now: t0}
	svc := NewService(store, Options{Clock: clock.Now, Policy: wideEstimates()})
	h := session(t, store, clock, "build-bot")
	ctx := t.Context()
	big, _ := svc.Request(ctx, h, urgent(UrgencyHigh), Amounts{MemoryBytes: 100 * gib})
	clock.Advance(time.Second)
	small, _ := svc.Request(ctx, h, testStep(), Amounts{})
	if big.State != Queued || small.State != Queued {
		t.Fatalf("with no machine: %s and %s, want both queued", big.State, small.State)
	}
	if err := resource.NewService(store, clock.Now).ReportMachine(ctx, acme, "node:builder-1", resource.Machine{
		Name: "builder-1", Memory: resource.Amount{Total: 64 * gib, Free: 40 * gib},
		Disk: resource.Amount{Total: 500 * gib, Free: 300 * gib},
	}); err != nil {
		t.Fatal(err)
	}
	if n, err := svc.Admit(ctx, acme); err != nil || n != 1 {
		t.Fatalf("admit: %d, %v; want 1", n, err)
	}
	var gotBig, gotSmall Lease
	if err := svc.Read(ctx, acme, func(v *View) { gotBig, _ = v.Lease(big.ID); gotSmall, _ = v.Lease(small.ID) }); err != nil {
		t.Fatal(err)
	}
	if gotBig.State != Queued || gotSmall.State != Granted || gotSmall.Machine != "builder-1" {
		t.Errorf("big %s, small %s on %q; want big queued, small granted on builder-1", gotBig.State, gotSmall.State, gotSmall.Machine)
	}
}

// wideEstimates is the default policy, letting an estimate be 32 times
// its floor, for tests of steps larger than any machine.
func wideEstimates() Policy {
	p := DefaultPolicy()
	p.EstimateTimes = 32
	return p
}

// A request that would wait past the most queued leases of its agent, or
// of its customer, is refused, and nothing is recorded for it.
func TestAFullQueueRefusesMore(t *testing.T) {
	store := memory.New()
	clock := &testClock{now: t0}
	p := DefaultPolicy()
	p.QueuedPerAgent, p.QueuedPerCustomer = 2, 3
	svc := NewService(store, Options{Clock: clock.Now, Policy: p})
	ctx := t.Context()
	one, two := session(t, store, clock, "build-bot"), session(t, store, clock, "test-bot")
	for i := range 2 {
		if l, err := svc.Request(ctx, one, testStep(), Amounts{}); err != nil || l.State != Queued {
			t.Fatalf("queued request %d: %+v, %v", i, l, err)
		}
	}
	if _, err := svc.Request(ctx, one, testStep(), Amounts{}); !errors.Is(err, ErrQueueFull) {
		t.Fatalf("an agent's third queued request: %v, want ErrQueueFull", err)
	}
	if l, err := svc.Request(ctx, two, testStep(), Amounts{}); err != nil || l.State != Queued {
		t.Fatalf("another agent's request: %+v, %v", l, err)
	}
	if _, err := svc.Request(ctx, two, testStep(), Amounts{}); !errors.Is(err, ErrQueueFull) {
		t.Fatalf("the customer's fourth queued request: %v, want ErrQueueFull", err)
	}
	var queued int
	if err := svc.Read(ctx, acme, func(v *View) { queued = len(v.Queue()) }); err != nil || queued != 3 {
		t.Errorf("queued: %d, %v; want 3", queued, err)
	}
}
