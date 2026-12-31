package node

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/lease"
	"github.com/marcelomatao/dispatchyard/internal/resource"
)

// useMemory gives the cgroup dir a use of n bytes beside 1000 that can be
// taken back.
func useMemory(t *testing.T, dir, n string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil { //nolint:gosec // a test's own folder
		t.Fatal(err)
	}
	for name, v := range map[string]string{
		"cgroup.events": "populated 1\n", "memory.current": n + "\n",
		"memory.stat": "active_file 400\ninactive_file 600\nslab_reclaimable 0\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(v), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// The agent reports the memory of every step it holds, capped through its
// socket, before it stopped too, or in a pod. A step it cannot measure is
// left out, not reported as using none.
func TestTheAgentReportsItsStepsMemory(t *testing.T) {
	rec := &recorder{}
	leases := &heldLeases{pods: []lease.PodHeld{{LeaseID: "lse_pod", PodUID: testPodUID, MemoryBytes: 64 << 20}}}
	a := joinedAgentTo(t, leases, new(atomic.Bool), rec)
	a.Every = 20 * time.Millisecond
	a.CgroupRoot = fakeCgroup(t, "memory\n")
	a.Socket = filepath.Join(t.TempDir(), "node.sock")
	useMemory(t, filepath.Join(a.CgroupRoot, "dy-lse_1"), "3000")
	useMemory(t, filepath.Join(a.CgroupRoot, "dy-lse_2"), "5000")
	if err := os.WriteFile(filepath.Join(a.CgroupRoot, "dy-lse_2", "memory.stat"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	a.PodsRoot, a.StepPods = t.TempDir(), onlyPods{testPodUID}
	if err := os.WriteFile(filepath.Join(a.PodsRoot, "cgroup.controllers"), []byte("memory\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	useMemory(t, podCgroup(t, a.PodsRoot, testPodUID), "9000")
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- a.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
	want := []resource.StepUse{{LeaseID: "lse_1", MemoryBytes: 2000}, {LeaseID: "lse_pod", MemoryBytes: 8000}}
	waitUntil(t, func() bool {
		rec.mu.Lock()
		defer rec.mu.Unlock()
		return len(rec.got) > 0 && slices.Equal(rec.got[len(rec.got)-1].Steps, want)
	})
}

// A broker older than the agent refuses a report with steps. It gets the
// machine's room without them, so the machine does not go stale there.
func TestABrokerThatKnowsNoStepsStillGetsTheRoom(t *testing.T) {
	var mu sync.Mutex
	var bodies []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b := new(bytes.Buffer)
		_, _ = b.ReadFrom(r.Body)
		mu.Lock()
		defer mu.Unlock()
		bodies = append(bodies, b.String())
		if strings.Contains(b.String(), "steps") {
			fail(w, http.StatusBadRequest, "the body is not a report")
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "dy-lse_1")
	useMemory(t, dir, "3000")
	a := &Agent{Broker: u, hc: srv.Client(), Meter: fixedMeter{resource.Machine{Memory: resource.Amount{Total: 8000, Free: 3000}}},
		stepDirs: []func() map[string]string{func() map[string]string { return map[string]string{"lse_1": dir} }}}
	if err := a.report(t.Context()); err != nil {
		t.Fatalf("report = %v", err)
	}
	if len(bodies) != 2 || !strings.Contains(bodies[1], `"free":3000`) {
		t.Errorf("the broker was sent %q", bodies)
	}
}
