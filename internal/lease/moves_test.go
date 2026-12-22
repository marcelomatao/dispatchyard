package lease

import (
	"errors"
	"testing"
	"time"
)

// A lease's life through the service: queued, granted, started and
// released by its agent, with what the step used.
func TestServiceMovesALease(t *testing.T) {
	svc, clock := newTestService(t)
	ctx := t.Context()
	l, err := svc.Request(ctx, buildBot(), testStep(), Amounts{})
	if err != nil {
		t.Fatal(err)
	}
	if l, err = svc.Queue(ctx, acme, l.ID, "no machine has room"); err != nil || l.State != Queued || l.Reason != "no machine has room" {
		t.Fatalf("queue: %+v, %v", l, err)
	}
	clock.Advance(time.Minute)
	if l, err = svc.Grant(ctx, acme, l.ID, "builder-1", ""); err != nil || l.State != Granted ||
		l.Machine != "builder-1" || !l.LapsesAt.Equal(clock.Now().Add(DefaultGrantLapse)) {
		t.Fatalf("grant: %+v, %v", l, err)
	}
	if l, err = svc.Start(ctx, acme, "node:builder-1", l.ID); err != nil || l.State != Running {
		t.Fatalf("start: %+v, %v", l, err)
	}
	used := Amounts{MemoryBytes: 3 << 30}
	if l, err = svc.Release(ctx, buildBot(), l.ID, used); err != nil || l.State != Released ||
		l.Reason != ReasonReleased || l.Used != used {
		t.Fatalf("release: %+v, %v", l, err)
	}
	if _, err := svc.Release(ctx, buildBot(), l.ID, Amounts{}); !errors.Is(err, ErrMove) {
		t.Errorf("a second release: %v, want ErrMove", err)
	}
}

// The service refuses every move a lease cannot make, and nothing is
// recorded for it.
func TestServiceRefusesMoves(t *testing.T) {
	svc, _ := newTestService(t)
	ctx := t.Context()
	l, err := svc.Request(ctx, buildBot(), testStep(), Amounts{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Start(ctx, acme, "node:builder-1", l.ID); !errors.Is(err, ErrMove) {
		t.Errorf("starting a lease never granted: %v, want ErrMove", err)
	}
	if _, err := svc.Grant(ctx, acme, l.ID, "builder-1", "anthropic-main"); !errors.Is(err, ErrInvalid) {
		t.Errorf("a grant of both: %v, want ErrInvalid", err)
	}
	if _, err := svc.Grant(ctx, acme, l.ID, "", ""); !errors.Is(err, ErrInvalid) {
		t.Errorf("a grant of nothing: %v, want ErrInvalid", err)
	}
	if _, err := svc.Queue(ctx, acme, "lse_nowhere", "x"); !errors.Is(err, ErrNoLease) {
		t.Errorf("queueing a lease that does not exist: %v, want ErrNoLease", err)
	}
	// Only the agent that holds a lease releases it.
	other := buildBot()
	other.Agent = "docs-bot"
	if _, err := svc.Release(ctx, other, l.ID, Amounts{}); !errors.Is(err, ErrNoLease) {
		t.Errorf("another agent's release: %v, want ErrNoLease", err)
	}
	var got Lease
	if err := svc.Read(ctx, acme, func(v *View) { got, _ = v.Lease(l.ID) }); err != nil || got.State != Requested {
		t.Errorf("after the refused moves the lease is %+v, %v; want still requested", got, err)
	}
}

// A grant whose step does not start in time lapses: the broker releases
// it, and a grant whose step started does not lapse.
func TestServiceLapsesGrants(t *testing.T) {
	clock := &testClock{now: t0}
	svc := NewService(newStore(), Options{Clock: clock.Now, GrantLapse: time.Minute})
	ctx := t.Context()
	idle, _ := svc.Request(ctx, buildBot(), testStep(), Amounts{})
	busy, _ := svc.Request(ctx, buildBot(), testStep(), Amounts{})
	for _, id := range []string{idle.ID, busy.ID} {
		if _, err := svc.Grant(ctx, acme, id, "builder-1", ""); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := svc.Start(ctx, acme, "node:builder-1", busy.ID); err != nil {
		t.Fatal(err)
	}
	clock.Advance(time.Minute - time.Second)
	if n, err := svc.Lapse(ctx, acme); err != nil || n != 0 {
		t.Errorf("before the grant lapses: %d lapsed, %v", n, err)
	}
	clock.Advance(time.Second)
	if n, err := svc.Lapse(ctx, acme); err != nil || n != 1 {
		t.Fatalf("when the grant lapses: %d lapsed, %v; want 1", n, err)
	}
	var gotIdle, gotBusy Lease
	if err := svc.Read(ctx, acme, func(v *View) { gotIdle, _ = v.Lease(idle.ID); gotBusy, _ = v.Lease(busy.ID) }); err != nil {
		t.Fatal(err)
	}
	if gotIdle.State != Released || gotIdle.Reason != ReasonLapsed || gotBusy.State != Running {
		t.Errorf("idle %s (%s), busy %s; want released (lapsed) and running", gotIdle.State, gotIdle.Reason, gotBusy.State)
	}
	if n, err := svc.Lapse(ctx, acme); err != nil || n != 0 {
		t.Errorf("a second sweep: %d lapsed, %v; want none", n, err)
	}
}
