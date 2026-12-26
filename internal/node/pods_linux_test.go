package node

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/lease"
)

const testPodUID = "3f6c1a2b-9d4e-4f5a-8b7c-0d1e2f3a4b5c"

// onlyPods are the pods that run steps.
type onlyPods []string

func (o onlyPods) UIDs(context.Context) (map[string]bool, error) {
	if len(o) == 0 {
		return nil, errors.New("the API server is away")
	}
	uids := map[string]bool{}
	for _, uid := range o {
		uids[uid] = true
	}
	return uids, nil
}

// podCgroup makes, under root, the cgroup the kubelet's systemd driver
// makes for a burstable pod, with the files the agent reads and writes.
func podCgroup(t *testing.T, root, uid string) string {
	t.Helper()
	dir := filepath.Join(root, "kubepods-burstable.slice", "kubepods-burstable-pod"+strings.ReplaceAll(uid, "-", "_")+".slice")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, v := range map[string]string{"memory.high": "max\n", "memory.peak": "4096\n"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(v), 0o644); err != nil { //nolint:gosec // a test's own folder
			t.Fatal(err)
		}
	}
	return dir
}

// A pod is found by its uid with either of the kubelet's cgroup drivers,
// two levels down at most; anything that is not a uid finds nothing.
func TestPodDirFindsAPodsCgroup(t *testing.T) {
	root := t.TempDir()
	systemd := podCgroup(t, root, testPodUID)
	if got, err := podDir(root, testPodUID); err != nil || got != systemd {
		t.Errorf("systemd's pod: %q, %v", got, err)
	}
	other := "0a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d"
	cgroupfs := filepath.Join(root, "burstable", "pod"+other)
	if err := os.MkdirAll(cgroupfs, 0o755); err != nil {
		t.Fatal(err)
	}
	if got, err := podDir(root, other); err != nil || got != cgroupfs {
		t.Errorf("cgroupfs' pod: %q, %v", got, err)
	}
	// A Guaranteed pod is right under root; a folder named as another pod
	// inside its own cgroup is not that pod.
	guaranteed := filepath.Join(root, "kubepods-pod"+strings.ReplaceAll(other, "-", "_")+".slice")
	victim := "22222222-3333-4444-8555-666666666666"
	if err := os.MkdirAll(filepath.Join(guaranteed, "kubepods-pod"+strings.ReplaceAll(victim, "-", "_")+".slice"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got, err := podDir(root, victim); err == nil {
		t.Errorf("a look-alike inside a pod's cgroup was taken for pod %s: %s", victim, got)
	}
	deep := "11111111-2222-4333-8444-555555555555"
	if err := os.MkdirAll(filepath.Join(root, "a", "b", "pod"+deep), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, uid := range []string{deep, "../../etc", "*", ""} {
		if got, err := podDir(root, uid); err == nil {
			t.Errorf("podDir(%q) = %q, want none", uid, got)
		}
	}
}

// The agent holds its node's leases' pods at their memory, and records
// the most memory each used once its lease is no longer running.
func TestTheAgentHoldsItsLeasesPods(t *testing.T) {
	leases := &heldLeases{pods: []lease.PodHeld{{LeaseID: "lse_1", PodUID: testPodUID, MemoryBytes: 64 << 20}}}
	a := joinedAgent(t, leases, &atomic.Bool{})
	root := t.TempDir()
	dir := podCgroup(t, root, testPodUID)
	a.PodsRoot, a.StepPods = root, onlyPods{testPodUID}
	if err := a.Run(t.Context()); !errors.Is(err, ErrNoCgroups) {
		t.Fatalf("a pods folder that is no cgroup: %v, want ErrNoCgroups", err)
	}
	if err := os.WriteFile(filepath.Join(root, "cgroup.controllers"), []byte("cpu memory pids\n"), 0o644); err != nil { //nolint:gosec // a test's own folder
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- a.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
	read := func(name string) string {
		b, _ := os.ReadFile(filepath.Join(dir, name)) //nolint:gosec // a test's own folder
		return strings.TrimSpace(string(b))
	}
	waitUntil(t, func() bool { return read("memory.high") == "67108864" })
	// Rewritten, it is held again.
	if err := os.WriteFile(filepath.Join(dir, "memory.high"), []byte("max\n"), 0o644); err != nil { //nolint:gosec // a test's own folder
		t.Fatal(err)
	}
	waitUntil(t, func() bool { return read("memory.high") == "67108864" })
	leases.mu.Lock()
	leases.pods = nil
	leases.mu.Unlock()
	waitUntil(t, func() bool { leases.mu.Lock(); defer leases.mu.Unlock(); return leases.peak == 4096 })
}

func waitUntil(t *testing.T, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatal("waited in vain")
}

// A lease granted no memory holds its pod at none: the pod is measured,
// and its limit left as it is.
func TestAPodOfALeaseWithNoMemoryIsOnlyMeasured(t *testing.T) {
	leases := &heldLeases{pods: []lease.PodHeld{{LeaseID: "lse_1", PodUID: testPodUID, MemoryBytes: 0}}}
	a := joinedAgent(t, leases, &atomic.Bool{})
	root := t.TempDir()
	dir := podCgroup(t, root, testPodUID)
	if err := os.WriteFile(filepath.Join(root, "cgroup.controllers"), []byte("memory\n"), 0o644); err != nil { //nolint:gosec // a test's own folder
		t.Fatal(err)
	}
	a.PodsRoot, a.StepPods = root, onlyPods{testPodUID}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- a.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
	// Once the agent has read the pod twice, it has seen it.
	waitUntil(t, func() bool { leases.mu.Lock(); defer leases.mu.Unlock(); return leases.asked >= 2 })
	leases.mu.Lock()
	leases.pods = nil
	leases.mu.Unlock()
	waitUntil(t, func() bool { leases.mu.Lock(); defer leases.mu.Unlock(); return leases.peak == 4096 })
	if b, _ := os.ReadFile(filepath.Join(dir, "memory.high")); strings.TrimSpace(string(b)) != "max" { //nolint:gosec // a test's own folder
		t.Errorf("memory.high of a lease with no memory: %q, want max", b)
	}
}

// A pod's lease whose memory is below the agent's own floor is held at
// the floor, not at what the broker answered.
func TestAPodIsNeverHeldBelowTheAgentsFloor(t *testing.T) {
	leases := &heldLeases{pods: []lease.PodHeld{{LeaseID: "lse_1", PodUID: testPodUID, MemoryBytes: 4096}}}
	a := joinedAgent(t, leases, &atomic.Bool{})
	a.MinCap = 32 << 20
	root := t.TempDir()
	dir := podCgroup(t, root, testPodUID)
	if err := os.WriteFile(filepath.Join(root, "cgroup.controllers"), []byte("memory\n"), 0o644); err != nil { //nolint:gosec // a test's own folder
		t.Fatal(err)
	}
	a.PodsRoot, a.StepPods = root, onlyPods{testPodUID}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- a.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
	waitUntil(t, func() bool {
		b, _ := os.ReadFile(filepath.Join(dir, "memory.high")) //nolint:gosec // a test's own folder
		return strings.TrimSpace(string(b)) == "33554432"
	})
}

// The agent holds only pods that run steps, whichever the brokers name, and
// none while it cannot tell; with no way to tell, it does not start.
func TestTheAgentHoldsNoPodThatRunsNoStep(t *testing.T) {
	const other = "22222222-3333-4444-8555-666666666666"
	for name, tt := range map[string]struct {
		steps onlyPods
		want  string // the step's pod's memory.high
	}{
		"another program's pod":     {onlyPods{testPodUID}, "67108864"},
		"when it cannot tell which": {nil, "max"},
	} {
		t.Run(name, func(t *testing.T) {
			leases := &heldLeases{pods: []lease.PodHeld{{LeaseID: "lse_0", PodUID: other, MemoryBytes: 64 << 20},
				{LeaseID: "lse_1", PodUID: testPodUID, MemoryBytes: 64 << 20}}}
			a := joinedAgent(t, leases, &atomic.Bool{})
			a.PodsRoot = t.TempDir()
			step, stranger := podCgroup(t, a.PodsRoot, testPodUID), podCgroup(t, a.PodsRoot, other)
			if err := os.WriteFile(filepath.Join(a.PodsRoot, "cgroup.controllers"), []byte("memory\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := a.Run(t.Context()); !errors.Is(err, ErrNoStepPods) {
				t.Fatalf("with no StepPods: %v, want ErrNoStepPods", err)
			}
			a.StepPods = tt.steps
			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan error, 1)
			go func() { done <- a.Run(ctx) }()
			// Once it has asked three times, it has gone over the pods twice.
			waitUntil(t, func() bool { leases.mu.Lock(); defer leases.mu.Unlock(); return leases.asked >= 3 })
			cancel()
			<-done
			if got := readTrim(filepath.Join(stranger, "memory.high")); got != "max" {
				t.Errorf("the pod that runs no step is held at %s", got)
			}
			if got := readTrim(filepath.Join(step, "memory.high")); got != tt.want {
				t.Errorf("the step's pod: memory.high %s, want %s", got, tt.want)
			}
		})
	}
}
