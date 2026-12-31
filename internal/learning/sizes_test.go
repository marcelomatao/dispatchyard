package learning

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"math/rand/v2"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/agentsession"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/identity/role"
	"github.com/marcelomatao/dispatchyard/internal/learned"
	"github.com/marcelomatao/dispatchyard/internal/lease"
	"github.com/marcelomatao/dispatchyard/internal/resource"
	memstore "github.com/marcelomatao/dispatchyard/internal/store/memory"
	"github.com/marcelomatao/dispatchyard/internal/views"
)

const (
	acme = "acme"
	mib  = 1 << 20
	gib  = 1 << 30
)

var check = lease.Step{Kind: "test", Repo: "acme/shop", Command: "make check"}

// broker runs steps on one large machine, whose learned sizes are in use
// for tests, on a clock of its own.
type broker struct {
	now    time.Time
	leases *lease.Service
	store  eventlog.Store
	policy lease.Policy
	fixed  *lease.Service // of a policy that uses no learned sizes
	values *learned.Service
	sizes  *Sizes
	holder lease.Holder
	// others are the agents that make the runs in turn with holder.
	others []lease.Holder
}

func newBroker(t *testing.T) *broker {
	t.Helper()
	return newBrokerOn(t, 1000*gib, 9000*gib)
}

// newBrokerOn is newBroker with a machine of memory and disk, a tenth of
// them in use.
func newBrokerOn(t *testing.T, memory, disk uint64) *broker {
	t.Helper()
	b := &broker{now: time.Date(2026, 12, 26, 9, 0, 0, 0, time.UTC)}
	clock, store := func() time.Time { return b.now }, memstore.New()
	policy := lease.DefaultPolicy()
	policy.LearnedSizes = []string{"test"}
	policy.StaleAfter = 1000 * time.Hour
	b.store, b.policy = store, policy
	b.leases = lease.NewService(store, lease.Options{Clock: clock, Policy: policy})
	unlearned := policy
	unlearned.LearnedSizes = nil
	b.fixed = lease.NewService(store, lease.Options{Clock: clock, Policy: unlearned})
	b.values, b.sizes = learned.NewService(store, clock), NewSizes(store, clock, policy)
	if err := resource.NewService(store, clock).ReportMachine(t.Context(), acme, "node:big", resource.Machine{Name: "big",
		Memory: resource.Amount{Total: memory, Free: memory / 10 * 9}, Disk: resource.Amount{Total: disk, Free: disk / 10 * 9}}); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"bot", "other-bot"} {
		s, err := agentsession.New(store, agentsession.Options{Clock: clock}).Register(t.Context(), agentsession.Agent{Customer: acme, Name: name}, "")
		if err != nil {
			t.Fatal(err)
		}
		b.others = append(b.others, lease.Holder{Customer: acme, SessionID: s.ID, Agent: name, Owner: "ana"})
	}
	b.holder, b.others = b.others[0], b.others[1:]
	return b
}

// run runs s, which needs memory and says it used disk, and returns its
// cap. A step that needs more than its cap is measured at it.
func (b *broker) run(t *testing.T, s lease.Step, memory, disk uint64) uint64 {
	t.Helper()
	return b.runMeasured(t, s, memory, disk, b.leases.MeasuredUse)
}

// runMeasured is run, with the memory recorded by measured.
func (b *broker) runMeasured(t *testing.T, s lease.Step, memory, disk uint64,
	measured func(context.Context, eventlog.CustomerID, string, string, uint64) error,
) uint64 {
	t.Helper()
	b.now = b.now.Add(time.Second)
	if len(b.others) > 0 {
		b.holder, b.others = b.others[0], append(b.others[1:], b.holder)
	}
	l, err := b.leases.Request(t.Context(), b.holder, s, lease.Amounts{})
	if err != nil || l.State != lease.Granted {
		t.Fatalf("Request = %+v, %v", l, err)
	}
	_, limit, err := b.leases.StartOn(t.Context(), acme, "big", l.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := measured(t.Context(), acme, "big", l.ID, min(memory, limit.MemoryBytes)); err != nil {
		t.Fatal(err)
	}
	if _, err := b.leases.Release(t.Context(), b.holder, l.ID, lease.Amounts{DiskBytes: disk}, lease.Change{}); err != nil {
		t.Fatal(err)
	}
	return limit.MemoryBytes
}

func (b *broker) learn(t *testing.T) int {
	t.Helper()
	n, err := b.sizes.Learn(t.Context(), acme)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func (b *broker) size(t *testing.T, s lease.Step) (lease.Room, learned.Value) {
	t.Helper()
	var r lease.Room
	var now learned.Value
	if err := b.values.Read(t.Context(), acme, func(v *learned.View) {
		l, _ := v.Of(lease.SizesLoop, lease.SizeOf(s)...)
		if v, ok := l.Now(); ok {
			now = v
			if err := json.Unmarshal(v.Data, &r); err != nil {
				t.Error(err)
			}
		}
	}); err != nil {
		t.Fatal(err)
	}
	return r, now
}

// The floor holds until there are enough runs. Then the size is the 95th
// percentile plus a margin, which shrinks as runs pile up, and it settles.
func TestSizesNeedEnoughRuns(t *testing.T) {
	b := newBroker(t)
	r := rand.New(rand.NewPCG(1, 2))
	used := func() uint64 { return uint64(900+r.IntN(200)) * mib }
	for i := range MinRuns - 1 {
		if limit := b.run(t, check, used(), 0); limit != 4*gib || b.learn(t) != 0 {
			t.Fatalf("run %d: a cap of %d, or a size, before there are enough runs", i, limit)
		}
	}
	b.run(t, check, used(), 0)
	if n := b.learn(t); n != 1 {
		t.Fatalf("%d sizes learned from %d runs", n, MinRuns)
	}
	first, v := b.size(t, check)
	if first.MemoryBytes < 1100*mib || first.MemoryBytes > 1700*mib || first.DiskBytes != 5*gib || v.Runs != MinRuns ||
		!strings.Contains(v.Why, "95th percentile of the last 10 runs, plus 42%") {
		t.Errorf("the first size: %+v, %+v", first, v)
	}
	changes := 0
	for range 100 {
		if limit := b.run(t, check, used(), 0); limit < 1100*mib {
			t.Fatalf("a cap of %d MiB, under what runs need", limit/mib)
		}
		changes += b.learn(t)
	}
	last, _ := b.size(t, check)
	if last.MemoryBytes >= first.MemoryBytes || changes > 3 {
		t.Errorf("after 100 more runs, %d changes, %d MiB after %d MiB", changes, last.MemoryBytes/mib, first.MemoryBytes/mib)
	}
	if n := b.learn(t); n != 0 {
		t.Errorf("a batch with nothing new changed %d sizes", n)
	}
	other := check
	other.Command = "make race"
	if r, _ := b.size(t, other); r != (lease.Room{}) || b.run(t, other, gib, 0) != 4*gib {
		t.Errorf("another command got a size: %+v", r)
	}
}

// One run at its cap raises the size at once, however few runs there are,
// up to as much as an agent may ask for, and no further.
func TestAHitRaisesTheSizeAtOnce(t *testing.T) {
	b := newBroker(t)
	for _, want := range []uint64{4, 6, 9, 14, 16, 16} { // each 1.5 times the last, to 64 MiB, at most 4 floors
		limit := b.run(t, check, 100*gib, 0)
		if limit/gib != want && limit != 13824*mib {
			t.Fatalf("a cap of %d MiB, want about %d GiB", limit/mib, want)
		}
		if n := b.learn(t); (n == 1) != (limit < 16*gib) {
			t.Fatalf("a hit at %d MiB changed %d sizes", limit/mib, n)
		}
	}
	// With many small runs, a hit still raises at once, and wears off once
	// enough runs did without it.
	b = newBroker(t)
	for range 30 {
		b.run(t, check, gib, 0)
	}
	b.learn(t)
	small, _ := b.size(t, check)
	b.run(t, check, 100*gib, 0)
	b.learn(t)
	raised, v := b.size(t, check)
	if raised.MemoryBytes < small.MemoryBytes*3/2 || !strings.Contains(v.Why, "a run hit its cap; 1 of the last 31 runs did") {
		t.Errorf("after a hit: %+v after %+v, %q", raised, small, v.Why)
	}
	for i := range recentHits {
		if r, _ := b.size(t, check); r != raised {
			t.Fatalf("%d runs after a hit: %+v", i, r)
		}
		b.run(t, check, gib, 0)
		b.learn(t)
	}
	if r, _ := b.size(t, check); r.MemoryBytes >= raised.MemoryBytes {
		t.Errorf("%d runs after a hit it is still %+v", recentHits, r)
	}
}

// A run measured with its file caches, which fill whatever room it has, never
// counts as one that hit its cap, and teaches no size above the floor. Below
// the floor its peak is more than the step needs, so it teaches as any other.
func TestRunsMeasuredWithTheirCaches(t *testing.T) {
	b := newBroker(t)
	for range 3 * MinRuns {
		if limit := b.runMeasured(t, check, 100*gib, 0, b.leases.Measured); limit != 4*gib {
			t.Fatalf("a cap of %d MiB, want the floor", limit/mib)
		}
		b.learn(t)
	}
	if _, v := b.size(t, check); strings.Contains(v.Why, "hit its cap") || !strings.Contains(v.Why, "with their file caches") {
		t.Errorf("learned because %q", v.Why)
	}
	b = newBroker(t)
	for range MinRuns {
		b.runMeasured(t, check, gib, 0, b.leases.Measured)
	}
	b.learn(t)
	if r, _ := b.size(t, check); r.MemoryBytes < gib || r.MemoryBytes > 2*gib {
		t.Errorf("from runs of 1 GiB: %+v", r)
	}
}

// A run that comes near its cap without its caches has hit it.
func TestARunNearItsCapHitIt(t *testing.T) {
	for used, want := range map[uint64]int{3 * gib: 0, 3900 * mib: 1} {
		b := newBroker(t)
		b.run(t, check, used, 0)
		if n := b.learn(t); n != want {
			t.Errorf("%d MiB of 4 GiB used: %d sizes learned, want %d", used/mib, n, want)
		}
	}
}

// No size grows past what the customer's machine can give, beside what it
// uses itself, however often a step hits its cap and whatever disk its agent
// says it used: the step is always granted again.
func TestSizesFitTheMachines(t *testing.T) {
	b := newBrokerOn(t, 10*gib, 20*gib)
	for range 2 * MinRuns {
		if limit := b.run(t, check, 100*gib, 1<<50); limit > 7*gib {
			t.Fatalf("a cap of %d MiB on a machine of 10 GiB", limit/mib)
		}
		b.learn(t)
	}
	if r, _ := b.size(t, check); r != (lease.Room{MemoryBytes: 7 * gib, DiskBytes: 14 * gib}) {
		t.Errorf("the size is %+v, want what the machine can give and stay eased", r)
	}
	if n := b.learn(t); n != 0 {
		t.Errorf("a batch with nothing new changed %d sizes", n)
	}
}

// What an agent says it used can raise its disk, and lowers nothing.
func TestDiskIsNeverUnderItsFloor(t *testing.T) {
	for used, want := range map[uint64]uint64{0: 5 * gib, gib: 5 * gib, 8 * gib: 11648 * mib, 1 << 60: 20 * gib} {
		b := newBroker(t)
		for range MinRuns {
			b.run(t, check, gib, used)
		}
		b.learn(t)
		if r, _ := b.size(t, check); r.DiskBytes != want {
			t.Errorf("%d GiB used: %d MiB of disk, want %d", used/gib, r.DiskBytes/mib, want/mib)
		}
	}
}

// Once an admin rolls a size back, only runs after that teach a new one.
func TestARolledBackSizeIsLearnedAnew(t *testing.T) {
	b := newBroker(t)
	for range MinRuns {
		b.run(t, check, gib, 0)
	}
	b.learn(t)
	admin := role.NewIdentity("root@example.test", role.LevelD, role.Admin)
	if err := b.values.RollBack(t.Context(), admin, acme, lease.SizesLoop, lease.SizeOf(check), 1); err != nil {
		t.Fatal(err)
	}
	for i := range MinRuns {
		if n := b.learn(t); n != 0 {
			t.Fatalf("%d runs after a rollback a size was learned", i)
		}
		if limit := b.run(t, check, 2*gib, 0); limit != 4*gib {
			t.Errorf("a cap of %d after the rollback, want the floor", limit)
		}
	}
	if b.learn(t) != 1 {
		t.Fatal("no size was learned from the runs after the rollback")
	}
	if r, v := b.size(t, check); r.MemoryBytes < 2*gib || v.Version != 2 {
		t.Errorf("learned %+v, %+v", r, v)
	}
}

// A step still running when its size is rolled back was held at that size, so
// what it hit then teaches nothing, below the floor or above it.
func TestARunGrantedBeforeARollbackTeachesNothing(t *testing.T) {
	for _, size := range []uint64{gib, 8 * gib} {
		b := newBroker(t)
		in := learned.New{Of: lease.SizeOf(check), Data: lease.Room{MemoryBytes: size, DiskBytes: 5 * gib}, Runs: 12}
		if n, err := b.values.Put(t.Context(), acme, lease.SizesLoop, []learned.New{in}); err != nil || n != 1 {
			t.Fatalf("Put = %d, %v", n, err)
		}
		l, err := b.leases.Request(t.Context(), b.holder, check, lease.Amounts{})
		if err != nil {
			t.Fatal(err)
		}
		if _, limit, err := b.leases.StartOn(t.Context(), acme, "big", l.ID, ""); err != nil || limit.MemoryBytes != size {
			t.Fatalf("StartOn = %+v, %v; want the learned size", limit, err)
		}
		b.now = b.now.Add(time.Second)
		admin := role.NewIdentity("root@example.test", role.LevelD, role.Admin)
		if err := b.values.RollBack(t.Context(), admin, acme, lease.SizesLoop, lease.SizeOf(check), 1); err != nil {
			t.Fatal(err)
		}
		b.now = b.now.Add(time.Second)
		if err := b.leases.MeasuredUse(t.Context(), acme, "big", l.ID, size); err != nil {
			t.Fatal(err)
		}
		if _, err := b.leases.Release(t.Context(), b.holder, l.ID, lease.Amounts{}, lease.Change{}); err != nil {
			t.Fatal(err)
		}
		if n := b.learn(t); n != 0 {
			r, v := b.size(t, check)
			t.Errorf("the run at %d GiB put %+v in force: %q", size/gib, r, v.Why)
		}
	}
}

// While few runs count, one that hit its cap only raises the size: above the
// one in force, and with its disk as it is.
func TestAFewRunsOnlyRaise(t *testing.T) {
	b := newBroker(t)
	in := lease.Room{MemoryBytes: 8 * gib, DiskBytes: 9 * gib}
	if n, err := b.values.Put(t.Context(), acme, lease.SizesLoop, []learned.New{{Of: lease.SizeOf(check), Data: in, Runs: 12}}); err != nil || n != 1 {
		t.Fatalf("Put = %d, %v", n, err)
	}
	b.leases, b.fixed = b.fixed, b.leases
	if limit := b.run(t, check, 100*gib, 0); limit != 4*gib || b.learn(t) != 0 {
		r, _ := b.size(t, check)
		t.Errorf("a hit at the floor's cap of %d put %+v in force", limit, r)
	}
	b.leases = b.fixed
	if limit := b.run(t, check, 100*gib, 0); limit != 8*gib || b.learn(t) != 1 {
		t.Errorf("a hit at the learned cap, %d, raised nothing", limit)
	}
	if r, _ := b.size(t, check); r != (lease.Room{MemoryBytes: 12 * gib, DiskBytes: 9 * gib}) {
		t.Errorf("raised to %+v", r)
	}
}

// The runs of one agent alone never bring a size below the floor. With those
// of a second one they do.
func TestOneAgentsRunsStayAtTheFloor(t *testing.T) {
	b := newBroker(t)
	second := b.others
	b.others = nil
	for range MinRuns {
		b.run(t, check, 600*mib, 0)
	}
	b.learn(t)
	if limit := b.run(t, check, 600*mib, 0); limit != 4*gib {
		r, v := b.size(t, check)
		t.Errorf("a cap of %d MiB after one agent's runs: %+v, %q", limit/mib, r, v.Why)
	}
	b.others = second
	b.run(t, check, 600*mib, 0)
	b.learn(t)
	if r, _ := b.size(t, check); r.MemoryBytes >= gib {
		t.Errorf("after a second agent's run: %+v", r)
	}
}

// Runs that failed teach nothing, unless they hit their cap.
func TestFailedRunsTeachNothing(t *testing.T) {
	failed := func(b *broker) func(context.Context, eventlog.CustomerID, string, string, uint64) error {
		return func(ctx context.Context, c eventlog.CustomerID, machine, id string, peak uint64) error {
			return errors.Join(b.leases.MeasuredUse(ctx, c, machine, id, peak), b.leases.OutcomeOn(ctx, c, "ssh", machine, id, lease.Failed))
		}
	}
	b := newBroker(t)
	for range 2 * MinRuns {
		b.runMeasured(t, check, 100*mib, 0, failed(b))
	}
	if n := b.learn(t); n != 0 {
		t.Errorf("%d sizes learned from runs that failed", n)
	}
	b.runMeasured(t, check, 100*gib, 0, failed(b))
	if n := b.learn(t); n != 1 {
		t.Errorf("%d sizes learned from a run that hit its cap and failed", n)
	}
	if r, _ := b.size(t, check); r.MemoryBytes != 6*gib {
		t.Errorf("raised to %+v", r)
	}
}

// Runs that no node agent measured teach nothing.
func TestUnmeasuredRunsTeachNothing(t *testing.T) {
	b := newBroker(t)
	for range 2 * MinRuns {
		b.now = b.now.Add(time.Second)
		l, err := b.leases.Request(t.Context(), b.holder, check, lease.Amounts{})
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := b.leases.StartOn(t.Context(), acme, "big", l.ID, ""); err != nil {
			t.Fatal(err)
		}
		if _, err := b.leases.Release(t.Context(), b.holder, l.ID, lease.Amounts{MemoryBytes: 1}, lease.Change{}); err != nil {
			t.Fatal(err)
		}
	}
	if n := b.learn(t); n != 0 {
		t.Errorf("%d sizes learned from what the agent said", n)
	}
}

// slowStore takes a while to read each page of the log.
type slowStore struct {
	eventlog.Store
	page time.Duration
}

func (s slowStore) Read(ctx context.Context, c eventlog.CustomerID, from uint64, limit int) ([]eventlog.Event, error) {
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-time.After(s.page):
	}
	return s.Store.Read(ctx, c, from, limit)
}

// A log that takes longer to read than a batch may is learned from in the
// first batch all the same.
func TestALongLogIsLearnedFrom(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBroker(t)
		for range 2 * views.DefaultPageSize / 5 { // five events each
			b.run(t, check, gib, 0)
		}
		var log bytes.Buffer
		clock := func() time.Time { return b.now }
		stop := Start(t.Context(), []Loop{NewSizes(slowStore{b.store, 12 * time.Second}, clock, b.policy)}, Options{
			Customers: []eventlog.CustomerID{acme}, Logger: slog.New(slog.NewTextHandler(&log, nil))})
		time.Sleep(10 * time.Minute)
		stop(time.Minute)
		if r, _ := b.size(t, check); r.MemoryBytes == 0 || strings.Contains(log.String(), "failed") {
			t.Errorf("learned %+v; the log says %s", r, &log)
		}
	})
}
