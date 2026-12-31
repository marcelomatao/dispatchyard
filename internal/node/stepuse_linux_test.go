package node

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"maps"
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

// What the agent records of a step it capped is the most the step used while
// it ran, without the caches that the kernel can take back.
func TestTheAgentRecordsAStepsUse(t *testing.T) {
	leases := &heldLeases{}
	a := joinedAgent(t, leases, new(atomic.Bool))
	a.CgroupRoot = fakeCgroup(t, "memory\n")
	a.Socket = filepath.Join(t.TempDir(), "node.sock")
	a.madeCgroup = func(dir string) { useMemory(t, dir, "3000") }
	runAgent(t, a)
	if got := ask(t, a.Socket, CapRequest{Lease: "lse_1"}); got.Error != "" {
		t.Fatalf("ask = %+v", got)
	}
	dir := filepath.Join(a.CgroupRoot, "dy-lse_1")
	time.Sleep((minLooks + 1) * pollEvery)
	useMemory(t, dir, "8000")
	time.Sleep(3 * pollEvery)
	useMemory(t, dir, "1500")
	endStep(t, dir, "9000")
	eventually(t, "recording the peak", func() bool { return leases.peakNow() != 0 })
	if p := leases.peakNow(); p != 7000 || !leases.withoutCaches {
		t.Errorf("the peak is %d, want the 7000 it used without caches", p)
	}
}

// The agent measures a held pod on each pass, also while the brokers are out
// of reach. The use of a pod that started before the agent looked, or that it
// could not hold at first, is not known whole.
func TestTheAgentRecordsAPodsUse(t *testing.T) {
	const early, late, missed = "11111111-2222-4333-8444-555555555555", testPodUID, "22222222-3333-4444-8555-666666666666"
	root := t.TempDir()
	list, down, peaks := Pods{Pods: []lease.PodHeld{{LeaseID: "lse_early", PodUID: early}}}, false, map[string]Peak{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var p Peak
		switch {
		case down:
			w.WriteHeader(http.StatusServiceUnavailable)
		case r.URL.Path == PodsPath:
			_ = json.NewEncoder(w).Encode(list)
		case json.NewDecoder(r.Body).Decode(&p) == nil:
			peaks[strings.Split(r.URL.Path, "/")[4]] = p
		}
	}))
	defer srv.Close()
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.DiscardHandler)
	kept, err := newPending(t.TempDir(), log)
	if err != nil {
		t.Fatal(err)
	}
	a := &Agent{Broker: u, hc: srv.Client(), StepPods: onlyPods{early, late}}
	p := &podHolder{root: root, agent: a, pending: kept, log: log, held: map[string]*stepPeak{}, refused: map[string]bool{}, missed: map[string]bool{}}
	pass := func(use string) {
		for _, uid := range []string{early, late, missed} {
			dir := podCgroup(t, root, uid) // the kernel counts 4096 at most
			useMemory(t, dir, use)
		}
		p.hold(t.Context())
	}
	pass("1500")
	list.Pods = append(list.Pods, lease.PodHeld{LeaseID: "lse_late", PodUID: late}, lease.PodHeld{LeaseID: "lse_missed", PodUID: missed})
	pass("1500")
	a.StepPods = onlyPods{early, late, missed}
	pass("1500")
	down = true
	pass("3000")
	down = false
	for range minLooks {
		pass("1200")
	}
	list.Pods = nil
	pass("1200")
	want := map[string]Peak{"lse_early": {MemoryBytes: 4096}, "lse_late": {MemoryBytes: 2000, WithoutCaches: true}, "lse_missed": {MemoryBytes: 4096}}
	if !maps.Equal(peaks, want) {
		t.Errorf("the peaks are %+v, want %+v", peaks, want)
	}
}

// A broker older than the agent refuses a peak that says it is without
// caches. It gets the number alone.
func TestABrokerThatKnowsNoCachesStillGetsThePeak(t *testing.T) {
	var bodies []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b := new(bytes.Buffer)
		_, _ = b.ReadFrom(r.Body)
		bodies = append(bodies, b.String())
		if strings.Contains(b.String(), "caches") {
			fail(w, http.StatusBadRequest, "the body is not a peak")
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	a := &Agent{Broker: u, hc: srv.Client()}
	if err := a.sendPeak(t.Context(), "lse_1", Peak{MemoryBytes: 4096, WithoutCaches: true}); err != nil {
		t.Fatalf("sendPeak = %v", err)
	}
	if want := []string{`{"memory_bytes":4096,"without_caches":true}`, `{"memory_bytes":4096}`}; !slices.Equal(bodies, want) {
		t.Errorf("the broker was sent %q", bodies)
	}
}
