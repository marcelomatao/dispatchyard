package mcptransport

import (
	"strings"
	"testing"

	"github.com/marcelomatao/dispatchyard/internal/learned"
	"github.com/marcelomatao/dispatchyard/internal/lease"
	"github.com/marcelomatao/dispatchyard/internal/resource"
	"github.com/marcelomatao/dispatchyard/internal/store/memory"
)

// request_lease opens a lease in one of the caller's live sessions, and
// release hands it back; another agent can neither use the session nor
// release the lease.
func TestLeaseToolsActForTheCaller(t *testing.T) {
	store, clock := memory.New(), &fakeClock{now: t0}
	ts := newTools(store, clock)
	reg, err := callAs(t, ts.register(), &buildBot, registerIn{})
	if err != nil {
		t.Fatal(err)
	}
	in := requestLeaseIn{SessionID: reg.SessionID, Kind: "test", Repo: "dispatchyard", Command: "make check",
		Estimate: amountsIn{MemoryBytes: 4 << 30}}
	got, err := callAs(t, ts.requestLease(), &buildBot, in)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(got.LeaseID, "lse_") || got.State != string(lease.Queued) {
		t.Errorf("request_lease = %+v, want a queued lease, as no machine has reported", got)
	}
	docsBot := Caller{Customer: "acme", Agent: "docs-bot", Owner: "writers"}
	if _, err := callAs(t, ts.requestLease(), &docsBot, in); err == nil || !strings.Contains(err.Error(), "no session") {
		t.Errorf("request_lease in another agent's session: %v", err)
	}
	if _, err := callAs(t, ts.release(), &docsBot, releaseIn{LeaseID: got.LeaseID}); err == nil ||
		!strings.Contains(err.Error(), "no lease") {
		t.Errorf("release of another agent's lease: %v", err)
	}
	out, err := callAs(t, ts.release(), &buildBot, releaseIn{LeaseID: got.LeaseID, Used: amountsIn{MemoryBytes: 1 << 30}})
	if err != nil || out.LeaseID != got.LeaseID || out.State != string(lease.Released) || out.Reason != lease.ReasonReleased {
		t.Errorf("release = %+v, %v", out, err)
	}
	if _, err := callAs(t, ts.release(), &buildBot, releaseIn{LeaseID: got.LeaseID}); err == nil ||
		!strings.Contains(err.Error(), "already released") {
		t.Errorf("a second release: %v", err)
	}
	bad := in
	bad.Kind = "deploy"
	if _, err := callAs(t, ts.requestLease(), &buildBot, bad); err == nil || !strings.Contains(err.Error(), "kind") {
		t.Errorf("request_lease of another kind: %v", err)
	}
}

// With no log, the lease tools say so; on a failing log, they name no
// internals.
func TestLeaseToolsRefuseWhatTheyCannotServe(t *testing.T) {
	ts := newToolSet(ServerOptions{})
	if _, err := callAs(t, ts.requestLease(), &buildBot, requestLeaseIn{}); err == nil {
		t.Error("request_lease with no log = nil error")
	}
	if _, err := callAs(t, ts.release(), &buildBot, releaseIn{}); err == nil {
		t.Error("release with no log = nil error")
	}
	failing := newTools(failingLog{}, &fakeClock{now: t0})
	_, err := callAs(t, failing.release(), &buildBot, releaseIn{LeaseID: "lse_x"})
	if err == nil || !strings.Contains(err.Error(), "could not record") || strings.Contains(err.Error(), "/var/lib") {
		t.Errorf("release on a failing log: %v", err)
	}
}

// request_lease decides by the policy the server was given.
func TestRequestLeaseDecidesByTheServersPolicy(t *testing.T) {
	store, clock := memory.New(), &fakeClock{now: t0}
	p := lease.DefaultPolicy()
	p.Floors["test"] = lease.Amounts{}
	ts := newToolSet(ServerOptions{Log: store, Clock: clock.Now, LeasePolicy: p})
	if err := resource.NewService(store, clock.Now).ReportMachine(t.Context(), "acme", "node:m", resource.Machine{
		Name: "m", Memory: resource.Amount{Total: 100, Free: 100}, Disk: resource.Amount{Total: 100, Free: 100},
	}); err != nil {
		t.Fatal(err)
	}
	reg, err := callAs(t, ts.register(), &buildBot, registerIn{})
	if err != nil {
		t.Fatal(err)
	}
	// Under the default floors a test needs 4 GiB; under this policy, none.
	got, err := callAs(t, ts.requestLease(), &buildBot, requestLeaseIn{SessionID: reg.SessionID, Kind: "test", Repo: "r", Command: "c"})
	if err != nil || got.State != string(lease.Granted) {
		t.Errorf("request_lease = %+v, %v; want granted under the server's policy", got, err)
	}
}

// A release that says the size of its change gets the recorded change
// back; one that does not, as version 1 agents, gets version 1's result.
func TestReleaseTakesTheChangeSize(t *testing.T) {
	store, clock := memory.New(), &fakeClock{now: t0}
	ts := newTools(store, clock)
	reg, err := callAs(t, ts.register(), &buildBot, registerIn{})
	if err != nil {
		t.Fatal(err)
	}
	in := requestLeaseIn{SessionID: reg.SessionID, Kind: "test", Repo: "dispatchyard", Command: "make check"}
	for name, change := range map[string]*lease.Change{"version 1": nil, "version 2": {Commits: new(uint64)}} {
		got, err := callAs(t, ts.requestLease(), &buildBot, in)
		if err != nil {
			t.Fatal(err)
		}
		out, err := callAs(t, ts.release(), &buildBot, releaseIn{LeaseID: got.LeaseID, Change: change})
		if err != nil {
			t.Fatal(err)
		}
		if (out.Change != nil) != (change != nil) || (change != nil && *out.Change.Commits != 0) {
			t.Errorf("%s: release gave back change %+v, want %+v", name, out.Change, change)
		}
	}
}

// request_lease takes the step's urgency, and gives a queued step's place
// in the queue to a caller that asks for version 2's output, the same
// place the queue's view shows.
func TestRequestLeaseGivesTheQueuedStepsPlace(t *testing.T) {
	store, clock := memory.New(), &fakeClock{now: t0}
	ts := newTools(store, clock)
	reg, err := callAs(t, ts.register(), &buildBot, registerIn{})
	if err != nil {
		t.Fatal(err)
	}
	in := requestLeaseIn{SessionID: reg.SessionID, Kind: "test", Repo: "r", Command: "c", OutputVersion: "v2"}
	first, err := callAs(t, ts.requestLease(), &buildBot, in)
	if err != nil || first.State != string(lease.Queued) || first.Place != 1 {
		t.Fatalf("the first queued step: %+v, %v; want place 1", first, err)
	}
	urgent := in
	urgent.Urgency = lease.UrgencyHigh
	high, err := callAs(t, ts.requestLease(), &buildBot, urgent)
	if err != nil || high.Place != 1 {
		t.Fatalf("a more urgent step: %+v, %v; want place 1", high, err)
	}
	var place int
	if err := ts.leases.Read(t.Context(), "acme", func(v *lease.View) { place = v.Place(first.LeaseID) }); err != nil || place != 2 {
		t.Errorf("the first step's place is now %d, %v; want 2", place, err)
	}
	v1 := in
	v1.OutputVersion = ""
	if got, err := callAs(t, ts.requestLease(), &buildBot, v1); err != nil || got.Place != 0 {
		t.Errorf("version 1's output: %+v, %v; want no place", got, err)
	}
	bad := in
	bad.Urgency = "now"
	if _, err := callAs(t, ts.requestLease(), &buildBot, bad); err == nil || !strings.Contains(err.Error(), "urgency") {
		t.Errorf("an unknown urgency: %v", err)
	}
}

// request_lease gives the lease's start token, and its place when queued,
// only to a caller that asks for version 3's output; the lease keeps only
// the token's hash.
func TestRequestLeaseGivesTheStartTokenToVersionThree(t *testing.T) {
	store, clock := memory.New(), &fakeClock{now: t0}
	ts := newTools(store, clock)
	reg, err := callAs(t, ts.register(), &buildBot, registerIn{})
	if err != nil {
		t.Fatal(err)
	}
	in := requestLeaseIn{SessionID: reg.SessionID, Kind: "test", Repo: "r", Command: "c", OutputVersion: "v3"}
	got, err := callAs(t, ts.requestLease(), &buildBot, in)
	if err != nil || !strings.HasPrefix(got.StartToken, "lst_") || got.Place != 1 {
		t.Fatalf("version 3's output: %+v, %v; want a start token and place 1", got, err)
	}
	var l lease.Lease
	if err := ts.leases.Read(t.Context(), "acme", func(v *lease.View) { l, _ = v.Lease(got.LeaseID) }); err != nil ||
		l.StartHash == "" || strings.Contains(l.StartHash, got.StartToken) {
		t.Errorf("the lease keeps %q, %v", l.StartHash, err)
	}
	for _, version := range []string{"", "v1", "v2"} {
		in.OutputVersion = version
		if got, err := callAs(t, ts.requestLease(), &buildBot, in); err != nil || got.StartToken != "" {
			t.Errorf("output %q: %+v, %v; want no start token", version, got, err)
		}
	}
}

// request_lease passes on the broker's refusal of a request that would
// queue past the agent's most waiting, or of an estimate over its bound,
// as a tool error the agent can read.
func TestRequestLeaseSaysWhyItRefuses(t *testing.T) {
	store, clock := memory.New(), &fakeClock{now: t0}
	p := lease.DefaultPolicy()
	p.QueuedPerAgent = 1
	ts := newToolSet(ServerOptions{Log: store, Clock: clock.Now, LeasePolicy: p})
	reg, err := callAs(t, ts.register(), &buildBot, registerIn{})
	if err != nil {
		t.Fatal(err)
	}
	in := requestLeaseIn{SessionID: reg.SessionID, Kind: "test", Repo: "r", Command: "c"}
	if got, err := callAs(t, ts.requestLease(), &buildBot, in); err != nil || got.State != string(lease.Queued) {
		t.Fatalf("the first request, with no machine: %+v, %v; want queued", got, err)
	}
	if _, err := callAs(t, ts.requestLease(), &buildBot, in); err == nil || !strings.Contains(err.Error(), "waiting, its most") {
		t.Errorf("a request past the agent's queue: %v, want a refusal that says why", err)
	}
	in.Estimate.MemoryBytes = 1 << 50
	if _, err := callAs(t, ts.requestLease(), &buildBot, in); err == nil || !strings.Contains(err.Error(), "times the test floor") {
		t.Errorf("an estimate over its bound: %v, want a refusal that says why", err)
	}
}

// release takes how the step went, with the release or once after it, and
// gives it back only to a caller that sent one. What a runner said stands.
func TestReleaseTakesTheOutcome(t *testing.T) {
	store, clock := memory.New(), &fakeClock{now: t0}
	ts := newTools(store, clock)
	reg, err := callAs(t, ts.register(), &buildBot, registerIn{})
	if err != nil {
		t.Fatal(err)
	}
	begin := func() string {
		t.Helper()
		got, err := callAs(t, ts.requestLease(), &buildBot, requestLeaseIn{SessionID: reg.SessionID, Kind: "model_call", Repo: "r", Command: "c",
			TaskClass: "code-review", Level: "A", CanWait: true})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := ts.leases.Grant(t.Context(), "acme", got.LeaseID, "", "claude"); err != nil {
			t.Fatal(err)
		}
		if _, err := ts.leases.Start(t.Context(), "acme", "agent:build-bot", got.LeaseID); err != nil {
			t.Fatal(err)
		}
		return got.LeaseID
	}
	release := func(id, outcome string) (leaseOut, error) {
		return callAs(t, ts.release(), &buildBot, releaseIn{LeaseID: id, Outcome: outcome})
	}
	with := begin()
	if out, err := release(with, lease.Failed); err != nil || out.Outcome != lease.Failed || out.State != string(lease.Released) {
		t.Errorf("a release with an outcome: %+v, %v", out, err)
	}
	if _, err := release(with, lease.Succeeded); err == nil || !strings.Contains(err.Error(), "has its outcome") {
		t.Errorf("a second outcome: %v", err)
	}
	after := begin()
	if out, err := release(after, ""); err != nil || out.Outcome != "" {
		t.Errorf("a release without one: %+v, %v", out, err)
	}
	if out, err := release(after, lease.Succeeded); err != nil || out.Outcome != lease.Succeeded {
		t.Errorf("an outcome after the release: %+v, %v", out, err)
	}
	if _, err := release("lse_nope", lease.Succeeded); err == nil || !strings.Contains(err.Error(), "no lease") {
		t.Errorf("no such lease: %v", err)
	}
	if _, err := release(begin(), "perhaps"); err == nil {
		t.Error("an unknown outcome was taken")
	}
}

// release asks for a person's review of a change far larger than usual, only
// of a caller that sent an outcome with it.
func TestReleaseAsksForAReview(t *testing.T) {
	store, clock := memory.New(), &fakeClock{now: t0}
	ts := newTools(store, clock)
	reg, err := callAs(t, ts.register(), &buildBot, registerIn{})
	if err != nil {
		t.Fatal(err)
	}
	usual := lease.UsualOf(lease.Step{Kind: "model_call", Repo: "r", TaskClass: "code-review"})
	if _, err := learned.NewService(store, clock.Now).Put(t.Context(), "acme", lease.ChangesLoop, []learned.New{{Of: usual,
		Data: lease.ChangeUsual{Median: 10, P95: 300}, Runs: 40}}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		lines   uint64
		outcome string
		want    string
	}{{5000, lease.Succeeded, "person"}, {5000, "", ""}, {20, lease.Succeeded, ""}} {
		got, err := callAs(t, ts.requestLease(), &buildBot, requestLeaseIn{SessionID: reg.SessionID, Kind: "model_call", Repo: "r", Command: "c", TaskClass: "code-review"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := ts.leases.Grant(t.Context(), "acme", got.LeaseID, "", "claude"); err != nil {
			t.Fatal(err)
		}
		if _, err := ts.leases.Start(t.Context(), "acme", "agent:build-bot", got.LeaseID); err != nil {
			t.Fatal(err)
		}
		none := uint64(0)
		out, err := callAs(t, ts.release(), &buildBot, releaseIn{LeaseID: got.LeaseID, Outcome: tc.outcome, Change: &lease.Change{LinesAdded: &tc.lines, LinesRemoved: &none}})
		if err != nil || out.Review != tc.want {
			t.Errorf("%d lines with outcome %q: review %q, %v; want %q", tc.lines, tc.outcome, out.Review, err, tc.want)
		}
	}
}
