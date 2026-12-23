package lease

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/resource"

	"github.com/marcelomatao/dispatchyard/internal/agentsession"
	"github.com/marcelomatao/dispatchyard/internal/store/memory"
)

type testClock struct{ now time.Time }

func (c *testClock) Now() time.Time          { return c.now }
func (c *testClock) Advance(d time.Duration) { c.now = c.now.Add(d) }

// newTestService returns a service on a new log, its clock, and build-bot
// with a live session in it.
func newTestService(t *testing.T, opts Options) (*Service, *testClock, Holder) {
	t.Helper()
	clock := &testClock{now: t0}
	opts.Clock = clock.Now
	store := memory.New()
	return NewService(store, opts), clock, session(t, store, clock, "build-bot")
}

// session registers a session of agent in store, and returns it as a holder.
func session(t *testing.T, store *memory.Store, clock *testClock, agent string) Holder {
	t.Helper()
	s, err := agentsession.New(store, agentsession.Options{Clock: clock.Now}).Register(t.Context(),
		agentsession.Agent{Customer: acme, Name: agent, Owner: "ops"}, "")
	if err != nil {
		t.Fatal(err)
	}
	return Holder{Customer: acme, SessionID: s.ID, Agent: agent, Owner: "ops"}
}

func TestRequestOpensALease(t *testing.T) {
	svc, _, h := newTestService(t, Options{})
	est := Amounts{MemoryBytes: 8 << 30, CPUMillis: 2000}
	l, err := svc.Request(t.Context(), h, testStep(), est)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(l.ID, "lse_") || l.State != Queued || l.Reason != "no machine has reported its room" || l.Agent != "build-bot" || l.Owner != "ops" ||
		l.SessionID != h.SessionID || l.Step != testStep() || l.Estimate != est || !l.RequestedAt.Equal(t0) {
		t.Errorf("lease = %+v", l)
	}
	var got Lease
	if err := svc.Read(t.Context(), acme, func(v *View) { got, _ = v.Lease(l.ID) }); err != nil || got != l {
		t.Errorf("read back %+v, %v; want %+v", got, err, l)
	}
	other, err := svc.Request(t.Context(), h, testStep(), Amounts{})
	if err != nil || other.ID == l.ID {
		t.Errorf("a second request: %+v, %v; want a lease of its own", other, err)
	}
}

// The step's text comes from the agent: it is checked, and known secret
// shapes in it are masked before it is stored.
func TestRequestChecksAndMasksTheStep(t *testing.T) {
	svc, _, h := newTestService(t, Options{})
	secret := "ghp_" + strings.Repeat("a", 36)
	l, err := svc.Request(t.Context(), h, Step{Kind: "build", Repo: "dispatchyard",
		Command: "GITHUB_TOKEN=" + secret + " make build"}, Amounts{})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(l.Step.Command, secret) {
		t.Errorf("the command was stored with its secret: %q", l.Step.Command)
	}
	bad := map[string]Step{
		"another kind":           {Kind: "deploy", Repo: "r", Command: "c"},
		"no repo":                {Kind: "test", Command: "c"},
		"no command":             {Kind: "test", Repo: "r"},
		"a long repo":            {Kind: "test", Repo: strings.Repeat("r", MaxRepo+1), Command: "c"},
		"a long command":         {Kind: "test", Repo: "r", Command: strings.Repeat("c", MaxCommand+1)},
		"a command in bad UTF-8": {Kind: "test", Repo: "r", Command: "\xff"},
	}
	for name, step := range bad {
		if _, err := svc.Request(t.Context(), h, step, Amounts{}); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: error = %v, want ErrInvalid", name, err)
		}
	}
	if _, err := svc.Request(t.Context(), Holder{Customer: acme, Agent: "a"}, testStep(), Amounts{}); !errors.Is(err, ErrInvalid) {
		t.Errorf("no session: error = %v, want ErrInvalid", err)
	}
}

// A lease is for a live session of the caller's own agent.
func TestRequestNeedsALiveSessionOfTheAgent(t *testing.T) {
	store := memory.New()
	clock := &testClock{now: t0}
	svc := NewService(store, Options{Clock: clock.Now})
	h := session(t, store, clock, "build-bot")
	other := h
	other.Agent = "docs-bot"
	if _, err := svc.Request(t.Context(), other, testStep(), Amounts{}); !errors.Is(err, ErrNoSession) {
		t.Errorf("another agent's session: %v, want ErrNoSession", err)
	}
	none := h
	none.SessionID = "nowhere"
	if _, err := svc.Request(t.Context(), none, testStep(), Amounts{}); !errors.Is(err, ErrNoSession) {
		t.Errorf("no such session: %v, want ErrNoSession", err)
	}
	clock.Advance(time.Hour)
	if _, err := agentsession.NewSweeper(store, agentsession.SweeperOptions{
		Clock: clock.Now, Customers: []eventlog.CustomerID{acme},
	}).Sweep(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Request(t.Context(), h, testStep(), Amounts{}); !errors.Is(err, ErrStaleSession) {
		t.Errorf("a stale session: %v, want ErrStaleSession", err)
	}
}

// A request is admitted at once: granted on a machine with room, with its
// grant's lapse time, or queued with why it waits.
func TestRequestAdmitsAtOnce(t *testing.T) {
	store := memory.New()
	clock := &testClock{now: t0}
	svc := NewService(store, Options{Clock: clock.Now, GrantLapse: 2 * time.Minute, Policy: wideEstimates()})
	h := session(t, store, clock, "build-bot")
	if err := resource.NewService(store, clock.Now).ReportMachine(t.Context(), acme, "node:builder-1", resource.Machine{
		Name: "builder-1", Memory: resource.Amount{Total: 64 * gib, Free: 40 * gib},
		Disk: resource.Amount{Total: 500 * gib, Free: 300 * gib},
	}); err != nil {
		t.Fatal(err)
	}
	l, err := svc.Request(t.Context(), h, testStep(), Amounts{})
	if err != nil {
		t.Fatal(err)
	}
	if l.State != Granted || l.Machine != "builder-1" || !l.LapsesAt.Equal(t0.Add(2*time.Minute)) {
		t.Errorf("request with room: %+v, want granted on builder-1 until 2 minutes on", l)
	}
	big, err := svc.Request(t.Context(), h, testStep(), Amounts{MemoryBytes: 100 * gib})
	if err != nil {
		t.Fatal(err)
	}
	if big.State != Queued || !strings.Contains(big.Reason, "100.0 GiB of memory") {
		t.Errorf("a step larger than any machine: %+v, want queued with why", big)
	}
}

// An estimate may claim at most EstimateTimes its kind's floor of memory
// and of disk; a larger one is refused before anything is recorded. A
// model call, whose floor is zero, is not bounded by it.
func TestAnEstimateIsBoundedByItsFloor(t *testing.T) {
	store := memory.New()
	clock := &testClock{now: t0}
	svc := NewService(store, Options{Clock: clock.Now})
	h := session(t, store, clock, "build-bot")
	ctx := t.Context()
	floor := DefaultPolicy().Floors["test"]
	for name, est := range map[string]Amounts{
		"memory": {MemoryBytes: 4*floor.MemoryBytes + 1},
		"disk":   {DiskBytes: 4*floor.DiskBytes + 1},
	} {
		if _, err := svc.Request(ctx, h, testStep(), est); !errors.Is(err, ErrInvalid) {
			t.Errorf("an estimate over 4 times the floor's %s: %v, want ErrInvalid", name, err)
		}
	}
	if _, err := svc.Request(ctx, h, testStep(), Amounts{MemoryBytes: 4 * floor.MemoryBytes}); err != nil {
		t.Errorf("an estimate of 4 times the floor: %v", err)
	}
	call := Step{Kind: "model_call", Repo: "r", Command: "summarize"}
	if _, err := svc.Request(ctx, h, call, Amounts{MemoryBytes: 1 << 40, Tokens: 1 << 20}); err != nil {
		t.Errorf("a model call's estimate: %v", err)
	}
	var n int
	if err := svc.Read(ctx, acme, func(v *View) { n = len(v.Leases()) }); err != nil || n != 2 {
		t.Errorf("leases recorded: %d, %v; want 2, none for a refused estimate", n, err)
	}
}
