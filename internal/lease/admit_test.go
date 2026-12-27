package lease

import (
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/resource"
	"github.com/marcelomatao/dispatchyard/internal/store/memory"
)

func machineReport(t *testing.T, name string, memFree, memTotal, diskFree, diskTotal uint64, at time.Time,
	steps ...resource.StepUse,
) eventlog.Event {
	t.Helper()
	e, err := resource.MachineReported(acme, "node:"+name, resource.Machine{
		Name: name, Memory: resource.Amount{Total: memTotal, Free: memFree}, Disk: resource.Amount{Total: diskTotal, Free: diskFree},
		Steps: steps,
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
			name: "a model call on the account with no limit",
			events: func(t *testing.T) []eventlog.Event {
				return []eventlog.Event{accountReport(t, "a1", 0), accountReport(t, "a2"), accountReport(t, "a3", 0)}
			},
			lease: leaseOf("l", "a", "model_call", Amounts{}),
			want:  decision{account: "a2"},
		},
		{
			name: "an account of the broker's own calls is never used",
			events: func(t *testing.T) []eventlog.Event {
				own, err := resource.AccountReported(acme, "broker", resource.Account{Name: "own", Provider: "anthropic", BrokerOnly: true}, t0)
				if err != nil {
					t.Fatal(err)
				}
				return []eventlog.Event{own, accountReport(t, "z", 99)}
			},
			lease: leaseOf("l", "a", "model_call", Amounts{}),
			want:  decision{account: "z"},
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
	applyAll(t, v, []eventlog.Event{machineReport(t, "builder-1", 20*gib, 100*gib, 100*gib, 200*gib, t0.Add(time.Hour),
		resource.StepUse{LeaseID: "l1", MemoryBytes: 4 * gib}, resource.StepUse{LeaseID: "l2", MemoryBytes: 4 * gib},
		resource.StepUse{LeaseID: "l3", MemoryBytes: 4 * gib})})
	if got := v.admit(leaseOf("new", "other", "test", Amounts{}), time.Time{}); got.machine != "builder-1" {
		t.Errorf("admit = %+v, want builder-1, whose report now holds the running steps", got)
	}
}

// Running steps keep the room they were given until they end, however
// little of it they use when the machine reports.
func TestAdmitKeepsTheUnusedRoomOfRunningSteps(t *testing.T) {
	v := NewView()
	at := t0
	total, free := uint64(32*gib), uint64(20*gib)
	report := func() {
		applyAll(t, v, []eventlog.Event{machineReport(t, "builder-1", free, total, 100*gib, 200*gib, at)})
	}
	report()
	size := v.policy.size("render", Amounts{}).MemoryBytes
	given := uint64(0)
	for i := range 12 {
		id := fmt.Sprintf("l%d", i)
		if v.admit(leaseOf(id, fmt.Sprintf("agent-%d", i), "render", Amounts{}), at).machine == "" {
			break
		}
		given += size
		// Not path(): it records every lease as a test step, half this size.
		step := testStep()
		step.Kind = "render"
		applyAll(t, v, []eventlog.Event{
			requested(buildBot(), id, step, Amounts{}, "", t0),
			moveEvent(id, Granted, t0.Add(time.Second)),
			moveEvent(id, Running, t0.Add(time.Minute)),
		})
		at = t0.Add(time.Hour + time.Duration(i)*time.Second)
		free -= gib / 4 // the step has used 0.25 GiB so far, on its way to its size
		report()
	}
	if given > 20*gib {
		t.Errorf("admitted steps sized %d GiB in all on a machine with 20 GiB free", given/gib)
	}
}

// What a machine has free is less the room its leases' steps do not use
// yet: each step's size but its measured use, and the whole size of one
// that was not measured, until the lease is released.
func TestFreeKeepsWhatStepsDoNotUseYet(t *testing.T) {
	const mem, disk = 40 * gib, 100 * gib
	size := DefaultPolicy().Floors["test"]
	measured := func(id string, n uint64) resource.StepUse { return resource.StepUse{LeaseID: id, MemoryBytes: n} }
	tests := []struct {
		name  string
		moves map[string]State
		steps []resource.StepUse
		kept  uint64 // memory reserved
		disks uint64 // leases whose disk is reserved
	}{
		{name: "no lease"},
		{name: "granted", moves: map[string]State{"l1": Granted}, kept: size.MemoryBytes, disks: 1},
		{name: "running, not measured", moves: map[string]State{"l1": Running}, kept: size.MemoryBytes, disks: 1},
		{name: "running, part used", moves: map[string]State{"l1": Running}, steps: []resource.StepUse{measured("l1", gib)},
			kept: size.MemoryBytes - gib, disks: 1},
		{name: "running, all used", moves: map[string]State{"l1": Running},
			steps: []resource.StepUse{measured("l1", size.MemoryBytes)}, disks: 1},
		{name: "running, past its size", moves: map[string]State{"l1": Running},
			steps: []resource.StepUse{measured("l1", 3*size.MemoryBytes)}, disks: 1},
		{name: "taken back, still running", moves: map[string]State{"l1": TakenBack},
			steps: []resource.StepUse{measured("l1", gib)}, kept: size.MemoryBytes - gib, disks: 1},
		{name: "released, still measured", moves: map[string]State{"l1": Released}, steps: []resource.StepUse{measured("l1", gib)}},
		{name: "two steps", moves: map[string]State{"l1": Running, "l2": Running},
			steps: []resource.StepUse{measured("l1", gib)}, kept: 2*size.MemoryBytes - gib, disks: 2},
		{name: "a use of no lease here", steps: []resource.StepUse{measured("other", gib)}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			v := NewView()
			for id, s := range tt.moves {
				applyAll(t, v, path(id, s))
			}
			applyAll(t, v, []eventlog.Event{machineReport(t, "builder-1", mem, 64*gib, disk, 200*gib, t0.Add(time.Hour), tt.steps...)})
			m, _ := v.resources.Machine("builder-1")
			gotMem, gotDisk := v.free(m)
			if gotMem != mem-tt.kept || gotDisk != disk-tt.disks*size.DiskBytes {
				t.Errorf("free = %d, %d; want %d, %d", gotMem, gotDisk, mem-tt.kept, disk-tt.disks*size.DiskBytes)
			}
		})
	}
}

// A step's room is the one its grant holds, below its kind's floor or above
// it, not the size the policy would give it.
func TestFreeKeepsTheRoomOfTheGrant(t *testing.T) {
	const mem, disk = 40 * gib, 100 * gib
	floor := DefaultPolicy().Floors["test"]
	for name, held := range map[string]Room{
		"below the floor": {MemoryBytes: floor.MemoryBytes / 4, DiskBytes: floor.DiskBytes / 5},
		"above the floor": {MemoryBytes: 3 * floor.MemoryBytes, DiskBytes: 2 * floor.DiskBytes},
	} {
		for used, kept := range map[uint64]uint64{0: held.MemoryBytes, gib / 2: held.MemoryBytes - gib/2} {
			v := NewView()
			d := decision{machine: "builder-1", room: held}
			applyAll(t, v, []eventlog.Event{requested(buildBot(), "l1", testStep(), Amounts{}, "", t0),
				granted(acme, "l1", d, t0.Add(time.Minute), t0), moveEvent("l1", Running, t0.Add(time.Second)),
				machineReport(t, "builder-1", mem, 64*gib, disk, 200*gib, t0.Add(time.Hour), resource.StepUse{LeaseID: "l1", MemoryBytes: used})})
			m, _ := v.resources.Machine("builder-1")
			if gotMem, gotDisk := v.free(m); gotMem != mem-kept || gotDisk != disk-held.DiskBytes {
				t.Errorf("%s, %d used: free = %d, %d; want %d, %d", name, used, gotMem, gotDisk, mem-kept, disk-held.DiskBytes)
			}
		}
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
