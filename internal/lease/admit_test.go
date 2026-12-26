package lease

import (
	"math/rand/v2"
	"strings"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/resource"
	"github.com/marcelomatao/dispatchyard/internal/store/memory"
)

func machineReport(t *testing.T, name string, memFree, memTotal, diskFree, diskTotal uint64, at time.Time) eventlog.Event {
	t.Helper()
	e, err := resource.MachineReported(acme, "node:"+name, resource.Machine{
		Name: name, Memory: resource.Amount{Total: memTotal, Free: memFree}, Disk: resource.Amount{Total: diskTotal, Free: diskFree},
	}, at)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func accountReport(t *testing.T, name string, used ...uint64) eventlog.Event {
	t.Helper()
	a := resource.Account{Name: name, Provider: "anthropic"}
	for i, u := range used {
		a.Quotas = append(a.Quotas, resource.Quota{Name: "q" + string(rune('a'+i)), Limit: 100, Used: u, ResetsAt: t0.Add(time.Hour)})
	}
	e, err := resource.AccountReported(acme, "broker", a, t0)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

// lease returns a requested lease of kind by agent, with estimate.
func leaseOf(id, agent, kind string, estimate Amounts) Lease {
	return Lease{ID: id, Agent: agent, Step: Step{Kind: kind, Repo: "r", Command: "c"}, Estimate: estimate, State: Requested}
}

// Admission, case by case: where a step goes, or why it waits.
func TestAdmit(t *testing.T) {
	tests := []struct {
		name   string
		events func(t *testing.T) []eventlog.Event
		lease  Lease
		want   decision
	}{
		{
			name:   "no machine has reported",
			events: func(*testing.T) []eventlog.Event { return nil },
			lease:  leaseOf("l", "a", "test", Amounts{}),
			want:   decision{reason: "no machine has reported its room"},
		},
		{
			name: "the machine with the most memory left",
			events: func(t *testing.T) []eventlog.Event {
				return []eventlog.Event{
					machineReport(t, "small", 20*gib, 32*gib, 100*gib, 200*gib, t0),
					machineReport(t, "big", 40*gib, 64*gib, 100*gib, 200*gib, t0),
				}
			},
			lease: leaseOf("l", "a", "test", Amounts{}),
			want:  decision{machine: "big", room: Room{MemoryBytes: 4 * gib, DiskBytes: 5 * gib}},
		},
		{
			name: "a tight machine is never used",
			events: func(t *testing.T) []eventlog.Event {
				return []eventlog.Event{
					machineReport(t, "tight", 6*gib, 64*gib, 100*gib, 200*gib, t0),
					machineReport(t, "ok", 10*gib, 16*gib, 100*gib, 200*gib, t0),
				}
			},
			lease: leaseOf("l", "a", "test", Amounts{}),
			want:  decision{machine: "ok", room: Room{MemoryBytes: 4 * gib, DiskBytes: 5 * gib}},
		},
		{
			name: "every machine tight",
			events: func(t *testing.T) []eventlog.Event {
				return []eventlog.Event{machineReport(t, "m", 6*gib, 64*gib, 100*gib, 200*gib, t0)}
			},
			lease: leaseOf("l", "a", "test", Amounts{}),
			want:  decision{reason: "every machine is tight"},
		},
		{
			name: "a step that would bring the machine to the tight line",
			events: func(t *testing.T) []eventlog.Event {
				// 100 GiB, 15 free: a 4 GiB step leaves 11, 89% used, below 90%;
				// a 6 GiB one leaves 9, 91%.
				return []eventlog.Event{machineReport(t, "m", 15*gib, 100*gib, 100*gib, 200*gib, t0)}
			},
			lease: leaseOf("l", "a", "test", Amounts{MemoryBytes: 6 * gib}),
			want:  decision{reason: "no machine has 6.0 GiB of memory and 5.0 GiB of disk free"},
		},
		{
			name: "too little disk",
			events: func(t *testing.T) []eventlog.Event {
				return []eventlog.Event{machineReport(t, "m", 40*gib, 64*gib, 15*gib, 25*gib, t0)}
			},
			lease: leaseOf("l", "a", "render", Amounts{}),
			want:  decision{reason: "no machine has 8.0 GiB of memory and 20.0 GiB of disk free"},
		},
		{
			name: "a model call on the account with the most quota left",
			events: func(t *testing.T) []eventlog.Event {
				return []eventlog.Event{accountReport(t, "a1", 90, 10), accountReport(t, "a2", 50, 50)}
			},
			lease: leaseOf("l", "a", "model_call", Amounts{}),
			want:  decision{account: "a2"},
		},
		{
			name: "no account has quota left",
			events: func(t *testing.T) []eventlog.Event {
				return []eventlog.Event{accountReport(t, "a1", 100, 10), accountReport(t, "a2", 0, 150)}
			},
			lease: leaseOf("l", "a", "model_call", Amounts{}),
			want:  decision{reason: "no model account has quota left"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			v := NewView()
			applyAll(t, v, tc.events(t))
			if got := v.admit(tc.lease, time.Time{}); got != tc.want {
				t.Errorf("admit = %+v, want %+v", got, tc.want)
			}
		})
	}
}

// A lease already granted on a machine holds its size there until the
// machine's report can show its use: until its step started and a report
// came after its grant.
func TestAdmitCountsTheRoomOfGrantsTheReportCannotShow(t *testing.T) {
	v := NewView()
	applyAll(t, v, []eventlog.Event{machineReport(t, "builder-1", 20*gib, 100*gib, 100*gib, 200*gib, t0)})
	applyAll(t, v, path("l1", Granted)) // granted 1 s after the report, not started: holds 4 GiB
	applyAll(t, v, path("l2", Granted))
	applyAll(t, v, path("l3", Granted))
	if got := v.admit(leaseOf("new", "other", "test", Amounts{}), time.Time{}); got.machine != "" {
		t.Errorf("admit = %+v, want it to wait: 20 GiB less 12 held leaves 8, and 4 more reaches the tight line", got)
	}
	// The steps start and a new report shows their use: the room is no
	// longer counted twice.
	for _, id := range []string{"l1", "l2", "l3"} {
		applyAll(t, v, []eventlog.Event{moveEvent(id, Running, t0.Add(time.Minute))})
	}
	applyAll(t, v, []eventlog.Event{machineReport(t, "builder-1", 20*gib, 100*gib, 100*gib, 200*gib, t0.Add(time.Hour))})
	if got := v.admit(leaseOf("new", "other", "test", Amounts{}), time.Time{}); got.machine != "builder-1" {
		t.Errorf("admit = %+v, want builder-1, whose report now holds the running steps", got)
	}
}

// Within the limits on leases per agent and per customer.
func TestAdmitKeepsThePerAgentAndPerCustomerLimits(t *testing.T) {
	v := newView(Policy{Floors: DefaultPolicy().Floors, EnterTight: 0.9, LeaveTight: 0.8, PerAgent: 2, PerCustomer: 3})
	applyAll(t, v, []eventlog.Event{machineReport(t, "builder-1", 900*gib, 1000*gib, 900*gib, 1000*gib, t0)})
	applyAll(t, v, path("l1", Granted))
	applyAll(t, v, path("l2", Running))
	applyAll(t, v, path("l3", Released))
	got := v.admit(leaseOf("new", "build-bot", "test", Amounts{}), time.Time{})
	if got.machine != "" || !strings.Contains(got.reason, "build-bot holds 2 leases") {
		t.Errorf("a third lease of build-bot: %+v, want it to wait on its limit", got)
	}
	if got := v.admit(leaseOf("new", "docs-bot", "test", Amounts{}), time.Time{}); got.machine != "builder-1" {
		t.Errorf("docs-bot's first lease: %+v, want builder-1", got)
	}
	v.leases["l4"] = &Lease{ID: "l4", Agent: "docs-bot", State: Granted, Machine: "builder-1", Step: testStep()}
	if got := v.admit(leaseOf("new", "lead-bot", "test", Amounts{}), time.Time{}); !strings.Contains(got.reason, "customer holds 3 leases") {
		t.Errorf("a fourth lease of the customer: %+v, want it to wait on the customer's limit", got)
	}
}

// Whatever the machines and the leases already granted, admission never
// grants a step on a tight machine, or where the step brings memory or
// disk to the tight line.
func TestAdmitNeverPassesABand(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	p := DefaultPolicy()
	for i := range 2000 {
		v := NewView()
		var events []eventlog.Event
		for j := range 1 + r.IntN(4) {
			memTotal, diskTotal := uint64(8+r.IntN(120))*gib, uint64(20+r.IntN(500))*gib
			events = append(events, machineReport(t, "m"+string(rune('a'+j)),
				uint64(r.Int64N(int64(memTotal))), memTotal, uint64(r.Int64N(int64(diskTotal))), diskTotal, t0))
		}
		applyAll(t, v, events)
		for k := range r.IntN(4) {
			id := "g" + string(rune('a'+k))
			applyAll(t, v, []eventlog.Event{requested(buildBot(), id, testStep(), Amounts{}, "", t0.Add(time.Second))})
			if d := v.admit(Lease{ID: id, Agent: "x", Step: testStep(), State: Requested}, time.Time{}); d.machine != "" {
				applyAll(t, v, []eventlog.Event{granted(acme, id, d, t0.Add(time.Hour), t0.Add(2*time.Second))})
			}
		}
		l := leaseOf("new", "y", []string{"build", "test", "render"}[r.IntN(3)], Amounts{MemoryBytes: uint64(r.IntN(16)) * gib})
		d := v.admit(l, time.Time{})
		if d.machine == "" {
			continue
		}
		m, _ := v.resources.Machine(d.machine)
		mem, disk := v.free(m)
		size := p.size(l.Step.Kind, l.Estimate)
		if v.Tight(d.machine) || mem < size.MemoryBytes || disk < size.DiskBytes ||
			fraction(m.Memory.Total-(mem-size.MemoryBytes), m.Memory.Total) >= p.EnterTight ||
			fraction(m.Disk.Total-(disk-size.DiskBytes), m.Disk.Total) >= p.EnterTight {
			t.Fatalf("case %d: %+v admitted on %+v, past a band", i, l, m)
		}
	}
}

// A machine whose last report is older than StaleAfter gets no grant: its
// agent may have stopped. Once it reports again, the queue is admitted on
// it.
func TestAStaleMachineGetsNoGrant(t *testing.T) {
	store := memory.New()
	clock := &testClock{now: t0}
	svc := NewService(store, Options{Clock: clock.Now})
	machines := resource.NewService(store, clock.Now)
	report := func() {
		t.Helper()
		if err := machines.ReportMachine(t.Context(), acme, "node:builder-1", resource.Machine{
			Name: "builder-1", Memory: resource.Amount{Total: 64 * gib, Free: 40 * gib},
			Disk: resource.Amount{Total: 500 * gib, Free: 300 * gib},
		}); err != nil {
			t.Fatal(err)
		}
	}
	report()
	clock.Advance(5*time.Minute + time.Second)
	h := session(t, store, clock, "build-bot")
	l, err := svc.Request(t.Context(), h, testStep(), Amounts{})
	if err != nil || l.State != Queued || !strings.Contains(l.Reason, "in the last 5m0s") {
		t.Fatalf("a request with only a stale machine: %+v, %v; want queued, saying why", l, err)
	}
	report()
	if n, err := svc.Admit(t.Context(), acme); err != nil || n != 1 {
		t.Fatalf("Admit after a fresh report = %d, %v; want 1", n, err)
	}
}

// A computer whose name changed is still in the log by its old one, with a
// report that is fresh: only the policy's machine gets steps.
func TestOnlyThePolicysMachineGetsSteps(t *testing.T) {
	store := memory.New()
	clock := &testClock{now: t0}
	p := DefaultPolicy()
	p.OnlyMachine = "new-name"
	svc := NewService(store, Options{Clock: clock.Now, Policy: p})
	report := func(name string) {
		t.Helper()
		if err := resource.NewService(store, clock.Now).ReportMachine(t.Context(), acme, "machine:"+name, resource.Machine{
			Name: name, Memory: resource.Amount{Total: 64 * gib, Free: 40 * gib}, Disk: resource.Amount{Total: 500 * gib, Free: 300 * gib}}); err != nil {
			t.Fatal(err)
		}
	}
	report("old-name")
	h := session(t, store, clock, "build-bot")
	l, err := svc.Request(t.Context(), h, testStep(), Amounts{})
	if err != nil || l.State != Queued {
		t.Fatalf("with only the old name's report: %+v, %v", l, err)
	}
	report("new-name")
	if n, err := svc.Admit(t.Context(), acme); err != nil || n != 1 {
		t.Fatalf("Admit = %d, %v; want 1", n, err)
	}
	if err := svc.Read(t.Context(), acme, func(v *View) { l, _ = v.Lease(l.ID) }); err != nil || l.Machine != "new-name" {
		t.Errorf("the step went to %q, %v", l.Machine, err)
	}
}

// A quota that has reset since its last report is all there: an account that
// ran out is used again without another report.
func TestAdmitUsesAQuotaThatHasReset(t *testing.T) {
	v := NewView()
	applyAll(t, v, []eventlog.Event{accountReport(t, "a1", 100, 10)}) // it resets an hour after t0
	call := leaseOf("l", "a", "model_call", Amounts{})
	if got := v.admit(call, t0.Add(59*time.Minute)); got.account != "" {
		t.Errorf("before the reset: %+v", got)
	}
	if got := v.admit(call, t0.Add(time.Hour)); got.account != "a1" {
		t.Errorf("after the reset: %+v, want a1", got)
	}
}
