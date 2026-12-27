package lease

import (
	"errors"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/agentsession"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/store/memory"
)

// running returns a service on a new log, its clock, the log, build-bot's
// holder and a lease of it that is running on builder-1.
func running(t *testing.T) (*Service, *testClock, *memory.Store, Holder, Lease) {
	t.Helper()
	clock := &testClock{now: t0}
	store := memory.New()
	h := session(t, store, clock, "build-bot")
	svc := NewService(store, Options{Clock: clock.Now})
	l, err := svc.Request(t.Context(), h, testStep(), Amounts{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Grant(t.Context(), acme, l.ID, "builder-1", ""); err != nil {
		t.Fatal(err)
	}
	if l, err = svc.Start(t.Context(), acme, "node:builder-1", l.ID); err != nil {
		t.Fatal(err)
	}
	return svc, clock, store, h, l
}

// silence lets build-bot's heartbeats stop until its session is marked
// stale.
func silence(t *testing.T, store *memory.Store, clock *testClock) {
	t.Helper()
	clock.Advance(time.Hour)
	n, err := agentsession.NewSweeper(store, agentsession.SweeperOptions{Clock: clock.Now,
		Customers: []eventlog.CustomerID{acme}}).Sweep(t.Context())
	if err != nil || n != 1 {
		t.Fatalf("sweep: marked %d, %v; want one session stale", n, err)
	}
}

func lease(t *testing.T, svc *Service, id string) Lease {
	t.Helper()
	var l Lease
	if err := svc.Read(t.Context(), acme, func(v *View) { l, _ = v.Lease(id) }); err != nil {
		t.Fatal(err)
	}
	return l
}

func ask(t *testing.T, svc *Service, want int) {
	t.Helper()
	if n, err := svc.AskOwners(t.Context(), acme); err != nil || n != want {
		t.Errorf("asked %d owners, %v; want %d", n, err, want)
	}
}

// Heartbeats keep a lease. When they stop, the owner is asked, once for
// each silence, and the lease is held as it was however long it lasts.
func TestASilentAgentsOwnerIsAsked(t *testing.T) {
	svc, clock, store, h, l := running(t)
	ask(t, svc, 0)
	silence(t, store, clock)
	ask(t, svc, 1)
	ask(t, svc, 0)
	clock.Advance(30 * 24 * time.Hour)
	ask(t, svc, 0)
	got := lease(t, svc, l.ID)
	if got.State != Running || got.Asked != ReasonSilent || !got.AskedAt.Equal(t0.Add(time.Hour)) {
		t.Errorf("after a month of silence the lease is %+v; want it running, its owner asked", got)
	}
	// A heartbeat answers the question; the next silence asks again.
	if _, err := agentsession.New(store, agentsession.Options{Clock: clock.Now}).Heartbeat(t.Context(),
		agentsession.Agent{Customer: acme, Name: h.Agent, Owner: h.Owner}, h.SessionID, ""); err != nil {
		t.Fatal(err)
	}
	if got := lease(t, svc, l.ID); got.Asked != "" {
		t.Errorf("after a heartbeat the owner is still asked: %+v", got)
	}
	ask(t, svc, 0)
	silence(t, store, clock)
	ask(t, svc, 1)
}

// The owner of a lease whose session the view no longer holds is asked too,
// once: a lease granted long after its agent's session went stale.
func TestTheOwnerOfAForgottenSessionsLeaseIsAsked(t *testing.T) {
	v := NewView()
	applyAll(t, v, path("lse_1", Queued))
	if got := v.Silent(); len(got) != 0 {
		t.Errorf("a lease that holds no room is silent: %+v", got)
	}
	applyAll(t, v, []eventlog.Event{moveEvent("lse_1", Granted, t0)})
	if got := v.Silent(); len(got) != 1 || got[0].ID != "lse_1" {
		t.Errorf("silent: %+v, want lse_1", got)
	}
	applyAll(t, v, []eventlog.Event{ownerAsked(acme, "lse_1", ReasonSilent, t0)})
	if got := v.Silent(); len(got) != 0 {
		t.Errorf("silent once its owner was asked: %+v", got)
	}
	applyAll(t, v, []eventlog.Event{kept(acme, "user:ana", "lse_1", t0)})
	if got := v.Silent(); len(got) != 0 {
		t.Errorf("silent once its owner kept it: %+v", got)
	}
}

// The owner answers: keep, which holds the lease and asks no more for
// this silence, or release. Neither is taken while the owner is not
// asked: a lease whose agent is heard from is the agent's.
func TestTheOwnerAnswers(t *testing.T) {
	svc, clock, store, h, l := running(t)
	if _, err := svc.Keep(t.Context(), acme, "user:ana", l.ID, anyone); !errors.Is(err, ErrMove) {
		t.Errorf("keep before anyone was asked: %v, want ErrMove", err)
	}
	if _, err := svc.ReleaseFor(t.Context(), acme, "user:ana", l.ID, anyone); !errors.Is(err, ErrMove) {
		t.Errorf("release before anyone was asked: %v, want ErrMove", err)
	}
	silence(t, store, clock)
	ask(t, svc, 1)
	if _, err := svc.Keep(t.Context(), acme, "", l.ID, anyone); !errors.Is(err, ErrInvalid) {
		t.Errorf("keep by no one: %v, want ErrInvalid", err)
	}
	got, err := svc.Keep(t.Context(), acme, "user:ana", l.ID, anyone)
	if err != nil || got.State != Running || got.Asked != "" {
		t.Errorf("keep = %+v, %v; want it running, no longer asked", got, err)
	}
	ask(t, svc, 0)
	if _, err := svc.ReleaseFor(t.Context(), acme, "user:ana", l.ID, anyone); !errors.Is(err, ErrMove) {
		t.Errorf("release once kept: %v, want ErrMove", err)
	}
	// The agent is heard from again, then falls silent again.
	if _, err := agentsession.New(store, agentsession.Options{Clock: clock.Now}).Heartbeat(t.Context(),
		agentsession.Agent{Customer: acme, Name: h.Agent, Owner: h.Owner}, h.SessionID, ""); err != nil {
		t.Fatal(err)
	}
	silence(t, store, clock)
	ask(t, svc, 1)
	got, err = svc.ReleaseFor(t.Context(), acme, "user:ana", l.ID, anyone)
	if err != nil || got.State != Released || got.Reason != ReasonOwner {
		t.Errorf("release = %+v, %v; want it released by its owner", got, err)
	}
	if _, err := svc.ReleaseFor(t.Context(), acme, "user:ana", l.ID, anyone); !errors.Is(err, ErrMove) {
		t.Errorf("a second release: %v, want ErrMove", err)
	}
	if _, err := svc.ReleaseFor(t.Context(), acme, "user:ana", "lse_none", anyone); !errors.Is(err, ErrNoLease) {
		t.Errorf("release of no lease: %v, want ErrNoLease", err)
	}
	ask(t, svc, 0)
}

// anyone lets any actor answer for an owner.
func anyone(Lease) bool { return true }

// Only someone the caller lets answer for a lease's owner may keep or
// release it, judged on the lease as the log has it; with no judge at all,
// no one may.
func TestOnlyWhoMayAnswersForTheOwner(t *testing.T) {
	svc, clock, store, h, l := running(t)
	silence(t, store, clock)
	ask(t, svc, 1)
	var seen Lease
	ownerOnly := func(got Lease) bool { seen = got; return got.Owner == "someone else" }
	for _, may := range []func(Lease) bool{nil, ownerOnly} {
		if _, err := svc.Keep(t.Context(), acme, "user:eve", l.ID, may); !errors.Is(err, ErrNotOwner) {
			t.Errorf("keep: %v, want ErrNotOwner", err)
		}
		if _, err := svc.ReleaseFor(t.Context(), acme, "user:eve", l.ID, may); !errors.Is(err, ErrNotOwner) {
			t.Errorf("release: %v, want ErrNotOwner", err)
		}
	}
	if seen.ID != l.ID || seen.Owner != h.Owner {
		t.Errorf("the judge saw %+v, want lease %s of owner %s", seen, l.ID, h.Owner)
	}
	if got := lease(t, svc, l.ID); got.Asked == "" || got.State != Running {
		t.Errorf("a refused answer moved the lease: %+v", got)
	}
}

// An ask or a keep for a lease that holds no room is the log disagreeing
// with itself.
func TestViewRefusesAnswersForLeasesThatHoldNoRoom(t *testing.T) {
	for name, e := range map[string]eventlog.Event{
		"asked":  ownerAsked(acme, "lse_1", ReasonSilent, t0.Add(time.Minute)),
		"kept":   kept(acme, "user:ana", "lse_1", t0.Add(time.Minute)),
		"absent": kept(acme, "user:ana", "lse_2", t0.Add(time.Minute)),
	} {
		v := NewView()
		applyAll(t, v, path("lse_1", Queued))
		if err := v.Apply(e); err == nil {
			t.Errorf("%s: the view took it", name)
		}
	}
}
