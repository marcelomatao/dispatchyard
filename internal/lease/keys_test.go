package lease

import (
	"errors"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/store/memory"
)

// accountLease returns a lease of h's that holds a model account.
func accountLease(t *testing.T, svc *Service, h Holder) Lease {
	t.Helper()
	step := testStep()
	step.Kind = "model_call"
	l, err := svc.Request(t.Context(), h, step, Amounts{})
	if err != nil {
		t.Fatal(err)
	}
	if l.State != Granted {
		if l, err = svc.Grant(t.Context(), acme, l.ID, "", "anthropic-main"); err != nil {
			t.Fatal(err)
		}
	}
	return l
}

// A model call's agent starts its own lease, with the key the vault
// issued; once the lease is released the key is to be revoked, once.
func TestStartAccountStartsAModelCallWithItsKey(t *testing.T) {
	svc, clock, h := newTestService(t, Options{})
	ctx := t.Context()
	l := accountLease(t, svc, h)
	if got, err := svc.Startable(ctx, h, l.ID); err != nil || got.Account != "anthropic-main" {
		t.Fatalf("startable: %+v, %v", got, err)
	}
	key := Key{ID: "openai/creds/step/k1", ExpiresAt: clock.Now().Add(time.Hour)}
	l, err := svc.StartAccount(ctx, h, l.ID, &key)
	if err != nil || l.State != Running || l.KeyID != key.ID || !l.KeyExpiresAt.Equal(key.ExpiresAt) {
		t.Fatalf("start: %+v, %v", l, err)
	}
	var unrevoked []Lease
	read := func() {
		t.Helper()
		if err := svc.Read(ctx, acme, func(v *View) { unrevoked = v.Unrevoked() }); err != nil {
			t.Fatal(err)
		}
	}
	if read(); len(unrevoked) != 0 {
		t.Errorf("a running lease's key is to be revoked: %v", unrevoked)
	}
	if err := svc.KeyRevoked(ctx, acme, l.ID); !errors.Is(err, ErrMove) {
		t.Errorf("revoking a running lease's key: %v, want ErrMove", err)
	}
	if _, err := svc.Release(ctx, h, l.ID, Amounts{}, Change{}); err != nil {
		t.Fatal(err)
	}
	if read(); len(unrevoked) != 1 || unrevoked[0].ID != l.ID {
		t.Fatalf("after release, to revoke: %v", unrevoked)
	}
	if err := svc.KeyRevoked(ctx, acme, l.ID); err != nil {
		t.Fatal(err)
	}
	if read(); len(unrevoked) != 0 {
		t.Errorf("after revoking, to revoke: %v", unrevoked)
	}
	if err := svc.KeyRevoked(ctx, acme, l.ID); !errors.Is(err, ErrMove) {
		t.Errorf("revoking twice: %v, want ErrMove", err)
	}
}

// A key is one lease's: another lease cannot start with it, since its
// release would revoke it.
func TestStartAccountRefusesAnotherLeasesKey(t *testing.T) {
	svc, clock, h := newTestService(t, Options{})
	key := &Key{ID: "openai/creds/step/k1", ExpiresAt: clock.Now().Add(time.Hour)}
	if _, err := svc.StartAccount(t.Context(), h, accountLease(t, svc, h).ID, key); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.StartAccount(t.Context(), h, accountLease(t, svc, h).ID, key); !errors.Is(err, ErrMove) {
		t.Errorf("a second lease with the same key: %v, want ErrMove", err)
	}
}

// With no vault the step starts with no key, and nothing is to revoke.
func TestStartAccountWithNoKey(t *testing.T) {
	svc, _, h := newTestService(t, Options{})
	l, err := svc.StartAccount(t.Context(), h, accountLease(t, svc, h).ID, nil)
	if err != nil || l.State != Running || l.KeyID != "" {
		t.Fatalf("start: %+v, %v", l, err)
	}
	if err := svc.KeyRevoked(t.Context(), acme, l.ID); !errors.Is(err, ErrMove) {
		t.Errorf("revoking no key: %v, want ErrMove", err)
	}
}

// Only the lease's own agent starts it, only once, and only a lease that
// holds an account: a machine's node agent starts the machine's leases.
func TestStartAccountRefuses(t *testing.T) {
	store := memory.New()
	clock := &testClock{now: t0}
	svc := NewService(store, Options{Clock: clock.Now})
	h := session(t, store, clock, "build-bot")
	other := session(t, store, clock, "docs-bot")
	ctx := t.Context()
	l := accountLease(t, svc, h)
	if _, err := svc.Startable(ctx, other, l.ID); !errors.Is(err, ErrNoLease) {
		t.Errorf("another agent: %v, want ErrNoLease", err)
	}
	if _, err := svc.StartAccount(ctx, other, l.ID, nil); !errors.Is(err, ErrNoLease) {
		t.Errorf("another agent's start: %v, want ErrNoLease", err)
	}
	if _, err := svc.StartAccount(ctx, h, "lse_nowhere", nil); !errors.Is(err, ErrNoLease) {
		t.Errorf("no such lease: %v, want ErrNoLease", err)
	}
	if _, err := svc.StartAccount(ctx, h, l.ID, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.StartAccount(ctx, h, l.ID, nil); !errors.Is(err, ErrMove) {
		t.Errorf("a second start: %v, want ErrMove", err)
	}
	m, err := svc.Request(ctx, h, testStep(), Amounts{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Grant(ctx, acme, m.ID, "builder-1", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.StartAccount(ctx, h, m.ID, nil); !errors.Is(err, ErrMove) {
		t.Errorf("a lease that holds a machine: %v, want ErrMove", err)
	}
}

// The view refuses a key for a lease that holds no account, a second key,
// and a revoke of a key the lease does not hold.
func TestViewRefusesKeyEventsThatDisagree(t *testing.T) {
	at := time.Date(2026, 12, 23, 9, 0, 0, 0, time.UTC)
	v := NewView()
	h := Holder{Customer: acme, SessionID: "ses_1", Agent: "build-bot", Owner: "ops"}
	step := testStep()
	step.Kind = "model_call"
	for _, e := range []eventlog.Event{
		requested(h, "lse_1", step, Amounts{}, "", at),
		granted(acme, "lse_1", decision{account: "anthropic-main"}, at.Add(time.Minute), at),
	} {
		if err := v.Apply(e); err != nil {
			t.Fatal(err)
		}
	}
	if err := v.Apply(keyIssued(acme, "lse_1", Key{ID: "k1"}, at)); err == nil {
		t.Error("a key for a lease that is not running was applied")
	}
	if err := v.Apply(started(acme, "agent:build-bot", "lse_1", at)); err != nil {
		t.Fatal(err)
	}
	if err := v.Apply(keyIssued(acme, "lse_1", Key{ID: "k1"}, at)); err != nil {
		t.Fatal(err)
	}
	if err := v.Apply(keyIssued(acme, "lse_1", Key{ID: "k2"}, at)); err == nil {
		t.Error("a second key was applied")
	}
	if err := v.Apply(keyRevoked(acme, "lse_1", "k2", at)); err == nil {
		t.Error("a revoke of a key the lease does not hold was applied")
	}
	if err := v.Apply(keyIssued(acme, "lse_nowhere", Key{ID: "k1"}, at)); err == nil {
		t.Error("a key for no lease was applied")
	}
}

// A granted machine lease is not its agent's to start: the error says
// it holds a machine, so its step can go to its runner.
func TestStartableSaysAMachineLeaseHoldsAMachine(t *testing.T) {
	clock := &testClock{now: t0}
	store := memory.New()
	h := session(t, store, clock, "build-bot")
	svc := NewService(store, Options{Clock: clock.Now})
	l, err := svc.Request(t.Context(), h, testStep(), Amounts{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Grant(t.Context(), acme, l.ID, "builder-1", ""); err != nil && !errors.Is(err, ErrMove) {
		t.Fatal(err)
	}
	if _, err := svc.Startable(t.Context(), h, l.ID); !errors.Is(err, ErrHoldsMachine) || !errors.Is(err, ErrMove) {
		t.Errorf("Startable = %v, want ErrHoldsMachine, an ErrMove", err)
	}
}
