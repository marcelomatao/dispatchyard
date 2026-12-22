//go:build integration

package mcptransport

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/marcelomatao/dispatchyard/internal/lease"
	"github.com/marcelomatao/dispatchyard/internal/store/sqlite"
)

// An agent on the socket asks for a lease and releases it, through the
// published schemas; each move is an event in the local customer's log.
func TestIntegrationSocketAgentRequestsAndReleasesALease(t *testing.T) {
	store, err := sqlite.Open(t.Context(), filepath.Join(t.TempDir(), "events.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	clock := &fakeClock{now: t0}
	cs := connectSocket(t, serveWithLog(t, ServerOptions{
		Version: "test", Log: store, Clock: clock.Now, HeartbeatEvery: 10 * time.Second, MissedBeats: 3,
	}))
	var reg registerOut
	call(t, cs, "register", map[string]any{}, &reg)
	var got leaseOut
	call(t, cs, "request_lease", map[string]any{
		"session_id": reg.SessionID, "kind": "build", "repo": "dispatchyard", "command": "make build",
		"estimate": map[string]any{"memory_bytes": 2 << 30},
	}, &got)
	if got.State != "queued" || got.Reason == "" {
		t.Errorf("request_lease = %+v", got)
	}
	// The schema refuses what the tool would never take.
	res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "request_lease", Arguments: map[string]any{
		"session_id": reg.SessionID, "kind": "deploy", "repo": "r", "command": "c",
	}})
	if err == nil && !res.IsError {
		t.Error("request_lease of a kind the schema does not name was taken")
	}
	var out leaseOut
	call(t, cs, "release", map[string]any{"lease_id": got.LeaseID, "used": map[string]any{"memory_bytes": 1 << 30}}, &out)
	if out.State != "released" {
		t.Errorf("release = %+v", out)
	}
	var l lease.Lease
	if err := lease.NewService(store, lease.Options{}).Read(t.Context(), LocalCustomer, func(v *lease.View) {
		l, _ = v.Lease(got.LeaseID)
	}); err != nil {
		t.Fatal(err)
	}
	if l.State != lease.Released || l.Step.Command != "make build" || l.Estimate.MemoryBytes != 2<<30 || l.Used.MemoryBytes != 1<<30 {
		t.Errorf("the lease in the log: %+v", l)
	}
}
