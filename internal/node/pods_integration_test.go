//go:build integration && linux

package node

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/lease"
)

// The pods cgroup of a real Kubernetes node, and the uid of a pod on it
// that keeps trying to use 100 MiB more than the 64 MiB the test holds it
// at; CI's kubernetes-runner job sets both,
// on kind, and runs the test as root.
const (
	kubePodsRootEnv = "DISPATCHYARD_TEST_KUBE_PODS_ROOT"
	kubePodUIDEnv   = "DISPATCHYARD_TEST_KUBE_POD_UID"
)

// On a real node, the agent finds a lease's pod in the kubelet's cgroups,
// holds it at the lease's memory, which holds the pod's step there
// without ending it, and records the pod's peak once the lease ends.
func TestIntegrationTheAgentHoldsARealPod(t *testing.T) {
	root, uid := os.Getenv(kubePodsRootEnv), os.Getenv(kubePodUIDEnv)
	if root == "" || uid == "" {
		t.Skip(kubePodsRootEnv + " and " + kubePodUIDEnv + " are not set: no Kubernetes node to hold a pod on")
	}
	const held = 64 << 20
	leases := &heldLeases{pods: []lease.PodHeld{{LeaseID: "lse_1", PodUID: uid, MemoryBytes: held}}}
	a := joinedAgent(t, leases, &atomic.Bool{})
	a.PodsRoot = root
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- a.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
	dir, err := podDir(root, uid)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("the pod's cgroup: %s", dir)
	read := func(name string) string {
		b, _ := os.ReadFile(filepath.Join(dir, name)) //nolint:gosec // the pod's cgroup
		return string(b)
	}
	waitFor(t, time.Minute, "the pod held at the lease's memory", func() bool {
		return strings.TrimSpace(read("memory.high")) == strconv.Itoa(held)
	})
	waitFor(t, 2*time.Minute, "the pod's step held at that memory", func() bool {
		return count(read("memory.events"), "high") > 0
	})
	if n := count(read("memory.events"), "oom_kill"); n != 0 {
		t.Errorf("the pod's step was killed %d times; held, it should be slowed", n)
	}
	leases.mu.Lock()
	leases.pods = nil
	leases.mu.Unlock()
	waitFor(t, time.Minute, "the pod's peak recorded", func() bool {
		leases.mu.Lock()
		defer leases.mu.Unlock()
		return leases.peak > 0
	})
}

// count is the counter name in a cgroup's memory.events.
func count(events, name string) int {
	for line := range strings.SplitSeq(events, "\n") {
		if k, v, ok := strings.Cut(line, " "); ok && k == name {
			n, _ := strconv.Atoi(v)
			return n
		}
	}
	return 0
}

func waitFor(t *testing.T, within time.Duration, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(within); time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatalf("waited %v in vain for %s", within, what)
}
