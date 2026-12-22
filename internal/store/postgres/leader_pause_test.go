//go:build integration

package postgres

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/agentsession"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/leader"
	"github.com/marcelomatao/dispatchyard/internal/lease"
)

// elected is one broker running the election on its own pool: each term
// it leads, its fenced store comes on leading, and its end on stopped.
type elected struct {
	ticks   chan time.Time
	leading chan eventlog.Store
	stopped chan struct{}
	done    chan error
}

func elect(ctx context.Context, s *Store, holder string) *elected {
	e := &elected{ticks: make(chan time.Time), leading: make(chan eventlog.Store, 4), stopped: make(chan struct{}, 4),
		done: make(chan error, 1)}
	go func() {
		e.done <- leader.Run(ctx, s, leader.Options{Name: "scheduler", Holder: holder, TTL: time.Minute, Ticks: e.ticks},
			func(ctx context.Context, f leader.Fence) {
				e.leading <- leader.Fenced(s, f)
				<-ctx.Done()
				e.stopped <- struct{}{}
			})
	}()
	return e
}

func (e *elected) tick() { e.ticks <- time.Time{}; e.ticks <- time.Time{} }

func (e *elected) store(t *testing.T) eventlog.Store {
	t.Helper()
	select {
	case s := <-e.leading:
		return s
	case <-time.After(10 * time.Second):
		t.Fatal("not leading")
		return nil
	}
}

// A leader is paused past its lease; the other broker takes over and
// grants the waiting lease. When the paused one runs again, its grant of
// the same lease is refused by its fence, so the lease is granted once,
// and at its next tick it stops leading.
func TestIntegrationAPausedLeaderGrantsNothing(t *testing.T) {
	f := newFixture(t)
	f.setup(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	sa, sb := f.store(t), f.store(t)
	s, err := agentsession.New(sa, agentsession.Options{}).Register(ctx,
		agentsession.Agent{Customer: "acme", Name: "build-bot", Owner: "ops"}, "")
	if err != nil {
		t.Fatal(err)
	}
	var queued [2]lease.Lease
	for i := range queued {
		queued[i], err = lease.NewService(sa, lease.Options{}).Request(ctx, lease.Holder{Customer: "acme", SessionID: s.ID,
			Agent: "build-bot", Owner: "ops"}, lease.Step{Kind: "test", Repo: "r", Command: "make check"}, lease.Amounts{})
		if err != nil || queued[i].State != lease.Queued {
			t.Fatalf("request: %+v, %v; want it queued", queued[i], err)
		}
	}

	a := elect(ctx, sa, "broker-a")
	a.tick()
	asLeader := a.store(t)
	b := elect(ctx, sb, "broker-b")
	b.tick()
	if len(b.leading) != 0 {
		t.Fatal("b leads while a holds the lease")
	}
	// a is paused: no tick reaches it while its lease runs out.
	f.exec(t, f.super, "UPDATE "+ident(f.schema)+".leader SET expires_at = now() - interval '1 second'")
	b.tick()
	bAsLeader := b.store(t)
	if _, err := lease.NewService(bAsLeader, lease.Options{}).Grant(ctx, "acme", queued[0].ID, "builder-1", ""); err != nil {
		t.Fatalf("the new leader's grant: %v", err)
	}
	// a runs again, as if from where it was paused: none of its grants goes
	// through, whatever it decides.
	paused := lease.NewService(asLeader, lease.Options{})
	if _, err := paused.Grant(ctx, "acme", queued[1].ID, "builder-2", ""); !errors.Is(err, leader.ErrFenced) {
		t.Errorf("the paused leader's grant of the other lease: %v, want ErrFenced", err)
	}
	if _, err := paused.Grant(ctx, "acme", queued[0].ID, "builder-2", ""); err == nil {
		t.Error("the paused leader granted the lease the new leader granted")
	}
	a.tick()
	select {
	case <-a.stopped:
	case <-time.After(10 * time.Second):
		t.Fatal("the former leader still leads")
	}
	var grants int
	events, err := sa.Read(ctx, "acme", 1, 100)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range events {
		if e.Type == lease.TypeGranted {
			grants++
		}
	}
	if grants != 1 {
		t.Errorf("%d grants, want the new leader's one", grants)
	}
	cancel()
	for _, e := range []*elected{a, b} {
		if err := <-e.done; err != nil {
			t.Errorf("Run: %v", err)
		}
	}
}
