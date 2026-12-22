package leader

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

// fakeLeases keeps leases in memory, by a clock the test moves.
type fakeLeases struct {
	mu     sync.Mutex
	now    time.Time
	holder string
	term   uint64
	until  time.Time
	fail   error // returned by every call while set
}

func (l *fakeLeases) TakeLease(_ context.Context, _, holder string, ttl time.Duration) (uint64, bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.fail != nil {
		return 0, false, l.fail
	}
	if l.holder != "" && l.now.Before(l.until) {
		return 0, false, nil
	}
	l.holder, l.term, l.until = holder, l.term+1, l.now.Add(ttl)
	return l.term, true, nil
}

func (l *fakeLeases) RenewLease(_ context.Context, _, holder string, term uint64, ttl time.Duration) (bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.fail != nil {
		return false, l.fail
	}
	if l.holder != holder || l.term != term || !l.now.Before(l.until) {
		return false, nil
	}
	l.until = l.now.Add(ttl)
	return true, nil
}

func (l *fakeLeases) advance(d time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.now = l.now.Add(d)
}

func (l *fakeLeases) clock() time.Time {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.now
}

func (l *fakeLeases) failWith(err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.fail = err
}

// broker runs Run for holder on leases, and reports each term it leads and
// when it stops leading.
type broker struct {
	ticks   chan time.Time
	leading chan Fence
	stopped chan Fence
	done    chan error
}

func startBroker(ctx context.Context, t *testing.T, leases *fakeLeases, holder string) *broker {
	t.Helper()
	b := &broker{ticks: make(chan time.Time), leading: make(chan Fence, 8), stopped: make(chan Fence, 8), done: make(chan error, 1)}
	go func() {
		b.done <- Run(ctx, leases, Options{Name: "scheduler", Holder: holder, TTL: 15 * time.Second, Ticks: b.ticks,
			Clock: leases.clock}, func(ctx context.Context, f Fence) {
			b.leading <- f
			<-ctx.Done()
			b.stopped <- f
		})
	}()
	return b
}

// tick sends two ticks: the second goes through once the first is handled.
func (b *broker) tick() {
	b.ticks <- time.Time{}
	b.ticks <- time.Time{}
}

func (b *broker) wantLeading(t *testing.T, term uint64) {
	t.Helper()
	select {
	case f := <-b.leading:
		if f.Term != term {
			t.Fatalf("leading at term %d, want %d", f.Term, term)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("not leading at term %d", term)
	}
}

func (b *broker) wantStopped(t *testing.T) {
	t.Helper()
	select {
	case <-b.stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("still leading")
	}
}

// Of two brokers, one leads while it renews; when it is paused past its
// lease, the other takes over with the next term, and the paused one, once
// it runs again, stops leading at once.
func TestOneLeaderAndATakeOverWhenItPauses(t *testing.T) {
	leases := &fakeLeases{now: time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC)}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	a := startBroker(ctx, t, leases, "broker-a")
	a.tick()
	a.wantLeading(t, 1)
	b := startBroker(ctx, t, leases, "broker-b")
	for range 3 {
		leases.advance(5 * time.Second)
		a.tick() // a renews
		b.tick() // b finds it held
	}
	if len(b.leading) != 0 {
		t.Fatal("b leads while a renews")
	}
	// a is paused: it sends no tick while the lease runs out.
	leases.advance(16 * time.Second)
	b.tick()
	b.wantLeading(t, 2)
	a.tick() // a runs again: its renewal is refused
	a.wantStopped(t)
	if len(a.leading) != 0 {
		t.Fatal("a leads again while b holds the lease")
	}
	cancel()
	b.wantStopped(t)
	for _, br := range []*broker{a, b} {
		if err := <-br.done; err != nil {
			t.Errorf("Run: %v", err)
		}
	}
}

// A leader that cannot reach the store stops leading once its lease may
// have run out, though no one refused it, and leads again with a new term
// once the store answers and the lease is free.
func TestALeaderThatCannotRenewStops(t *testing.T) {
	leases := &fakeLeases{now: time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC)}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	a := startBroker(ctx, t, leases, "broker-a")
	a.tick()
	a.wantLeading(t, 1)
	leases.failWith(errors.New("the database is down"))
	leases.advance(10 * time.Second)
	a.tick() // the renewal fails, but the lease may still be a's
	if len(a.stopped) != 0 {
		t.Fatal("stopped leading while the lease may still be held")
	}
	leases.advance(6 * time.Second)
	a.tick() // past the lease: stop
	a.wantStopped(t)
	leases.failWith(nil)
	a.tick()
	a.wantLeading(t, 2)
}

func TestRunNeedsItsOptions(t *testing.T) {
	if err := Run(t.Context(), &fakeLeases{}, Options{Name: "scheduler"}, func(context.Context, Fence) {}); err == nil {
		t.Error("Run with no holder started")
	}
}

// With its own ticker, Run tries to take the lease at once, so a broker
// that starts alone leads without waiting a tick.
func TestRunTriesAtOnce(t *testing.T) {
	leases := &fakeLeases{now: time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC)}
	ctx, cancel := context.WithCancel(t.Context())
	led := make(chan Fence, 1)
	done := make(chan error, 1)
	go func() {
		done <- Run(ctx, leases, Options{Name: "scheduler", Holder: "broker-a", Clock: leases.clock},
			func(ctx context.Context, f Fence) {
				led <- f
				<-ctx.Done()
			})
	}()
	select {
	case f := <-led:
		if f.Term != 1 {
			t.Errorf("leading at term %d, want 1", f.Term)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Run waited for a tick before trying")
	}
	cancel()
	if err := <-done; err != nil {
		t.Errorf("Run: %v", err)
	}
}
