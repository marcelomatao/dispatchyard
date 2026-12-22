package mcptransport

import (
	"strings"
	"testing"

	"github.com/marcelomatao/dispatchyard/internal/lease"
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
