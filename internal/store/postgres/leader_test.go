//go:build integration

package postgres

import (
	"errors"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/eventlog/storetest"
	"github.com/marcelomatao/dispatchyard/internal/leader"
)

// One holder at a time holds a lease; it renews it while it holds it, and
// once its lease runs out another takes it, with the next term, after which
// the first can no longer renew.
func TestIntegrationLeases(t *testing.T) {
	f := newFixture(t)
	f.setup(t)
	a, b := f.store(t), f.store(t)
	ctx := t.Context()
	const ttl = time.Second
	term, ok, err := a.TakeLease(ctx, "scheduler", "broker-a", ttl)
	if err != nil || !ok || term != 1 {
		t.Fatalf("a takes the free lease: term %d, %v, %v; want term 1", term, ok, err)
	}
	if _, ok, err := b.TakeLease(ctx, "scheduler", "broker-b", ttl); err != nil || ok {
		t.Fatalf("b takes a's live lease: %v, %v; want not taken", ok, err)
	}
	if ok, err := a.RenewLease(ctx, "scheduler", "broker-a", term, ttl); err != nil || !ok {
		t.Fatalf("a renews: %v, %v", ok, err)
	}
	if ok, err := b.RenewLease(ctx, "scheduler", "broker-b", term, ttl); err != nil || ok {
		t.Errorf("b renews a's lease: %v, %v; want refused", ok, err)
	}
	// a stops renewing: its lease runs out, by the database's clock.
	f.exec(t, f.super, "UPDATE "+ident(f.schema)+".leader SET expires_at = now() - interval '1 second'")
	if ok, err := a.RenewLease(ctx, "scheduler", "broker-a", term, ttl); err != nil || ok {
		t.Errorf("a renews a lease that ran out: %v, %v; want refused", ok, err)
	}
	next, ok, err := b.TakeLease(ctx, "scheduler", "broker-b", ttl)
	if err != nil || !ok || next != term+1 {
		t.Fatalf("b takes the lease that ran out: term %d, %v, %v; want term %d", next, ok, err, term+1)
	}
	if ok, err := a.RenewLease(ctx, "scheduler", "broker-a", term, ttl); err != nil || ok {
		t.Errorf("a renews after b took over: %v, %v; want refused", ok, err)
	}
	if other, ok, err := a.TakeLease(ctx, "elsewhere", "broker-a", ttl); err != nil || !ok || other != 1 {
		t.Errorf("another lease name: term %d, %v, %v; want its own term 1", other, ok, err)
	}
	if _, _, err := a.TakeLease(ctx, "scheduler", "", ttl); err == nil {
		t.Error("a lease with no holder was taken")
	}
}

// The app role may not delete a lease, which would start its term again
// from one, or empty the table.
func TestIntegrationLeasesAreNeverDeleted(t *testing.T) {
	f := newFixture(t)
	f.setup(t)
	if _, _, err := f.store(t).TakeLease(t.Context(), "scheduler", "broker-a", time.Second); err != nil {
		t.Fatal(err)
	}
	app := f.connect(t, f.app)
	leader := ident(f.schema) + ".leader"
	for _, sql := range []string{"DELETE FROM " + leader, "TRUNCATE " + leader} {
		_, err := app.Exec(t.Context(), sql)
		wantRefused(t, sql, err)
	}
}

// An append made under a fence goes through only while the fence's lease
// is held at its term: a leader whose lease ran out, or was taken by
// another, has its appends refused, and nothing of them is written.
func TestIntegrationFencedAppends(t *testing.T) {
	f := newFixture(t)
	f.setup(t)
	a, b := f.store(t), f.store(t)
	ctx := t.Context()
	term, _, err := a.TakeLease(ctx, "scheduler", "broker-a", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	fence := leader.Fence{Name: "scheduler", Term: term}
	appendOne := func(s *Store, fence leader.Fence) error {
		head, err := s.Head(ctx, "acme")
		if err != nil {
			t.Fatal(err)
		}
		return s.AppendFenced(ctx, head, storetest.Events("acme", head, 1), fence)
	}
	if err := appendOne(a, fence); err != nil {
		t.Fatalf("an append by the leader: %v", err)
	}
	if err := appendOne(b, leader.Fence{Name: "scheduler", Term: term + 1}); !errors.Is(err, leader.ErrFenced) {
		t.Errorf("an append under a term that never led: %v, want ErrFenced", err)
	}
	f.exec(t, f.super, "UPDATE "+ident(f.schema)+".leader SET expires_at = now() - interval '1 second'")
	if err := appendOne(a, fence); !errors.Is(err, leader.ErrFenced) {
		t.Errorf("an append after the lease ran out: %v, want ErrFenced", err)
	}
	next, ok, err := b.TakeLease(ctx, "scheduler", "broker-b", time.Minute)
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	if err := appendOne(a, fence); !errors.Is(err, leader.ErrFenced) {
		t.Errorf("the former leader's append: %v, want ErrFenced", err)
	}
	if err := appendOne(b, leader.Fence{Name: "scheduler", Term: next}); err != nil {
		t.Errorf("the new leader's append: %v", err)
	}
	if head, err := a.Head(ctx, "acme"); err != nil || head.Seq != 2 {
		t.Errorf("head at %d, %v; want the leaders' two events only", head.Seq, err)
	}
	// Plain appends, which no one fences, are not refused.
	head, _ := a.Head(ctx, "acme")
	if err := a.Append(ctx, head, storetest.Events("acme", head, 1)); err != nil {
		t.Errorf("an unfenced append: %v", err)
	}
}
