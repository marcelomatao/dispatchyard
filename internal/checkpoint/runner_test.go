package checkpoint

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/store/memory"
)

const globex eventlog.CustomerID = "c-globex"

// runnerFixture is a Runner over an in-memory log and checkpoint store, on a
// fake clock, that counts what it takes and what fails.
type runnerFixture struct {
	log    *memory.Store
	store  *MemoryStore
	clk    *fakeClock
	r      *Runner
	logged *bytes.Buffer
	taken  atomic.Int64
	failed atomic.Int64
	// took receives once for each checkpoint taken.
	took chan struct{}
}

func newRunnerFixture(t *testing.T, p Policy, customers ...eventlog.CustomerID) *runnerFixture {
	t.Helper()
	f := &runnerFixture{log: memory.New(), store: NewMemoryStore(), clk: &fakeClock{now: testTime}, logged: &bytes.Buffer{},
		took: make(chan struct{}, 16)}
	c := newTestCheckpointer(t, f.log, f.store, newTestSigner(t, "broker-1"), p, f.clk)
	r, err := NewRunner(c, RunnerOptions{
		Customers: func(context.Context) ([]eventlog.CustomerID, error) { return customers, nil },
		Logger:    slog.New(slog.NewJSONHandler(f.logged, nil)),
		Taken: func() {
			f.taken.Add(1)
			f.took <- struct{}{}
		},
		Failed: func() { f.failed.Add(1) },
	})
	if err != nil {
		t.Fatalf("new runner: %v", err)
	}
	f.r = r
	return f
}

// seqs returns the seqs of customer's checkpoints.
func (f *runnerFixture) seqs(t *testing.T, customer eventlog.CustomerID) string {
	t.Helper()
	list, err := f.store.List(t.Context(), customer)
	if err != nil {
		t.Fatal(err)
	}
	seqs := make([]uint64, len(list))
	for i, c := range list {
		seqs[i] = c.Anchor.Seq
	}
	return fmt.Sprint(seqs)
}

func TestRunnerTickTakesEachCustomersDueCheckpoints(t *testing.T) {
	f := newRunnerFixture(t, Policy{Every: 3, Interval: 10 * time.Minute}, acme, globex)
	f.r.Tick(t.Context()) // both logs empty: nothing to sign
	if f.taken.Load() != 0 {
		t.Fatalf("took %d checkpoints of empty logs", f.taken.Load())
	}

	appendEvents(t, f.log, acme, 1)
	f.r.Tick(t.Context()) // acme's first event: its first checkpoint
	appendEvents(t, f.log, acme, 2)
	appendEvents(t, f.log, globex, 1)
	f.r.Tick(t.Context()) // acme two short of N, globex's first
	appendEvents(t, f.log, acme, 1)
	f.r.Tick(t.Context()) // acme at N since its checkpoint at seq 1
	if got := f.seqs(t, acme); got != "[1 4]" {
		t.Errorf("acme's checkpoints at %s, want [1 4]", got)
	}

	appendEvents(t, f.log, globex, 1)
	f.clk.Advance(10*time.Minute - time.Nanosecond)
	f.r.Tick(t.Context()) // globex one event on, just short of T
	f.clk.Advance(time.Nanosecond)
	f.r.Tick(t.Context()) // T since globex's checkpoint; acme has nothing new
	f.clk.Advance(time.Hour)
	f.r.Tick(t.Context()) // nothing new anywhere
	if got := f.seqs(t, globex); got != "[1 2]" {
		t.Errorf("globex's checkpoints at %s, want [1 2]", got)
	}
	if got := f.seqs(t, acme); got != "[1 4]" {
		t.Errorf("acme's checkpoints at %s, want [1 4]: nothing new means no checkpoint", got)
	}
	if f.taken.Load() != 4 || f.failed.Load() != 0 {
		t.Errorf("counted %d taken and %d failed, want 4 and 0", f.taken.Load(), f.failed.Load())
	}
}

// On stop, Flush takes a checkpoint of every log that moved on since its
// latest, though the policy would wait, and none of a log that did not.
func TestRunnerFlushTakesAFinalCheckpointOfWhatIsNew(t *testing.T) {
	f := newRunnerFixture(t, Policy{Every: 100, Interval: time.Hour}, acme, globex)
	appendEvents(t, f.log, acme, 1)
	appendEvents(t, f.log, globex, 1)
	f.r.Tick(t.Context())
	appendEvents(t, f.log, acme, 2)

	f.r.Flush(t.Context())
	if got := f.seqs(t, acme); got != "[1 3]" {
		t.Errorf("acme's checkpoints at %s, want [1 3]", got)
	}
	if got := f.seqs(t, globex); got != "[1]" {
		t.Errorf("globex's checkpoints at %s, want [1]: nothing new since", got)
	}
	f.r.Flush(t.Context())
	if f.taken.Load() != 3 {
		t.Errorf("counted %d taken, want 3: a second flush has nothing new", f.taken.Load())
	}
}

// Run takes checkpoints on each tick and, once ctx is done, a final one of
// each log that moved on; then it returns.
func TestRunnerRunTicksThenFlushesOnStop(t *testing.T) {
	f := newRunnerFixture(t, Policy{Every: 2}, acme)
	ticks := make(chan time.Time)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		f.r.Run(ctx, ticks)
	}()

	appendEvents(t, f.log, acme, 1)
	ticks <- f.clk.Now()
	<-f.took // the first event's checkpoint
	appendEvents(t, f.log, acme, 2)
	ticks <- f.clk.Now()
	<-f.took                        // N events on
	appendEvents(t, f.log, acme, 1) // one short of N: only the stop takes it
	ticks <- f.clk.Now()
	// An unbuffered send returns once Run has the tick, so this one returns
	// once it has finished the one before; nothing changes after it.
	ticks <- f.clk.Now()
	if got := f.seqs(t, acme); got != "[1 3]" {
		t.Errorf("before stop, checkpoints at %s, want [1 3]", got)
	}
	cancel()
	<-done
	if got := f.seqs(t, acme); got != "[1 3 4]" {
		t.Errorf("after stop, checkpoints at %s, want [1 3 4]", got)
	}
}

func TestRunnerRunEndsWhenTicksClose(t *testing.T) {
	f := newRunnerFixture(t, Policy{Every: 1}, acme)
	appendEvents(t, f.log, acme, 1)
	ticks := make(chan time.Time)
	close(ticks)
	f.r.Run(t.Context(), ticks)
	if got := f.seqs(t, acme); got != "[1]" {
		t.Errorf("checkpoints at %s, want the final one at [1]", got)
	}
}

// failingStore refuses every Append.
type failingStore struct{ *MemoryStore }

func (failingStore) Append(context.Context, Checkpoint) error { return errors.New("disk full") }

// An error writing one log's checkpoint is logged and counted, and does not
// stop the others or the runner.
func TestRunnerLogsAndCountsErrorsAndGoesOn(t *testing.T) {
	log, store := memory.New(), failingStore{NewMemoryStore()}
	clk := &fakeClock{now: testTime}
	c := newTestCheckpointer(t, log, store, newTestSigner(t, "broker-1"), Policy{Every: 1}, clk)
	var logged bytes.Buffer
	var failed atomic.Int64
	listed := 0
	r, err := NewRunner(c, RunnerOptions{
		Customers: func(context.Context) ([]eventlog.CustomerID, error) {
			listed++
			if listed == 1 {
				return nil, errors.New("registry unreadable")
			}
			return []eventlog.CustomerID{acme, globex}, nil
		},
		Logger: slog.New(slog.NewJSONHandler(&logged, nil)),
		Failed: func() { failed.Add(1) },
	})
	if err != nil {
		t.Fatal(err)
	}
	appendEvents(t, log, acme, 1)
	appendEvents(t, log, globex, 1)
	r.Tick(t.Context()) // the list fails
	r.Tick(t.Context()) // both appends fail
	if failed.Load() != 3 {
		t.Errorf("counted %d failures, want 3", failed.Load())
	}
	for _, want := range []string{"registry unreadable", "disk full", string(acme), string(globex)} {
		if !strings.Contains(logged.String(), want) {
			t.Errorf("the log does not mention %q:\n%s", want, logged.String())
		}
	}
}

func TestNewRunnerNeedsACheckpointerAndCustomers(t *testing.T) {
	clk := &fakeClock{now: testTime}
	c := newTestCheckpointer(t, memory.New(), NewMemoryStore(), newTestSigner(t, "k"), Policy{Every: 1}, clk)
	if _, err := NewRunner(nil, RunnerOptions{Customers: func(context.Context) ([]eventlog.CustomerID, error) {
		return nil, nil
	}}); !errors.Is(err, ErrInvalid) {
		t.Errorf("no checkpointer: err = %v, want ErrInvalid", err)
	}
	if _, err := NewRunner(c, RunnerOptions{}); !errors.Is(err, ErrInvalid) {
		t.Errorf("no customers: err = %v, want ErrInvalid", err)
	}
}

func TestCheckpointerFlushIgnoresThePolicyButNotTheChain(t *testing.T) {
	events := sealedEvents(acme, eventlog.Anchor{}, 4)
	log := &sliceLog{events: events[:2]}
	clk := &fakeClock{now: testTime}
	c := newTestCheckpointer(t, log, NewMemoryStore(), newTestSigner(t, "broker-1"), Policy{Every: 100}, clk)
	if _, ok, err := c.Flush(t.Context(), acme); err != nil || !ok {
		t.Fatalf("first flush: ok = %v, err = %v", ok, err)
	}
	if _, ok, err := c.Flush(t.Context(), acme); err != nil || ok {
		t.Fatalf("flush with nothing new: ok = %v, err = %v; want nothing taken", ok, err)
	}
	changed := events[1]
	changed.Actor = "intruder"
	changed = changed.Seal(events[0].Anchor())
	log.events = append([]eventlog.Event{events[0], changed}, sealedEvents(acme, changed.Anchor(), 2)...)
	if _, ok, err := c.Flush(t.Context(), acme); !errors.Is(err, eventlog.ErrBrokenChain) || ok {
		t.Fatalf("flush over a rewritten log: ok = %v, err = %v; want ErrBrokenChain", ok, err)
	}
}

// With Copy set, each tick and the flush copy every customer's
// checkpoints after taking them; a failed copy is logged and counted, and
// the next tick tries again.
func TestRunnerCopiesAfterEachTake(t *testing.T) {
	log, store, clk := memory.New(), NewMemoryStore(), &fakeClock{now: testTime}
	c := newTestCheckpointer(t, log, store, newTestSigner(t, "broker-1"), Policy{Every: 1, Interval: time.Hour}, clk)
	var copied []string
	var failed atomic.Int64
	fail := true
	logged := &bytes.Buffer{}
	r, err := NewRunner(c, RunnerOptions{
		Customers: func(context.Context) ([]eventlog.CustomerID, error) { return []eventlog.CustomerID{acme}, nil },
		Logger:    slog.New(slog.NewJSONHandler(logged, nil)),
		Failed:    func() { failed.Add(1) },
		Copy: func(ctx context.Context, cust eventlog.CustomerID) error {
			if fail {
				return errors.New("the bucket is down")
			}
			list, err := store.List(ctx, cust)
			copied = append(copied, fmt.Sprint(string(cust), len(list)))
			return err
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	appendEvents(t, log, acme, 1)
	r.Tick(t.Context())
	if failed.Load() != 1 || !strings.Contains(logged.String(), "the bucket is down") {
		t.Errorf("a failed copy: counted %d, logged %s", failed.Load(), logged)
	}
	fail = false
	appendEvents(t, log, acme, 1)
	r.Tick(t.Context())
	r.Flush(t.Context())
	if fmt.Sprint(copied) != "[c-acme2 c-acme2]" {
		t.Errorf("copies made: %v, want both checkpoints copied on the tick and again on the flush", copied)
	}
}
