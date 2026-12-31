package node

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

// runAgent runs a until the test ends.
func runAgent(t *testing.T, a *Agent) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- a.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("Run = %v", err)
		}
	})
	// The socket's file is there a moment before the socket answers.
	eventually(t, "answering on the agent's socket", func() bool {
		conn, err := (&net.Dialer{}).DialContext(t.Context(), "unix", a.Socket)
		if err == nil {
			_ = conn.Close()
		}
		return err == nil
	})
}

// eventually waits up to five seconds for ok.
func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatalf("%s did not happen", what)
}

func (h *heldLeases) peakNow() uint64 {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.peak
}

// endStep writes what the kernel would once a capped step ends.
func endStep(t *testing.T, dir string, peak string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "memory.peak"), []byte(peak+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "cgroup.events"), []byte("populated 0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

// The brokers go out of reach mid-step: the cap holds, the step's peak is
// kept, and it reaches the brokers once they are back.
func TestAnOutageLiftsNoCapAndLosesNoPeak(t *testing.T) {
	leases := &heldLeases{}
	down := new(atomic.Bool)
	a := joinedAgent(t, leases, down)
	a.Every = 50 * time.Millisecond
	a.CgroupRoot = fakeCgroup(t, "memory\n")
	a.Socket = filepath.Join(t.TempDir(), "node.sock")
	a.madeCgroup = func(dir string) {
		_ = os.WriteFile(filepath.Join(dir, "cgroup.events"), []byte("populated 1\n"), 0o600)
	}
	runAgent(t, a)
	if got := ask(t, a.Socket, CapRequest{Lease: "lse_1"}); got.Error != "" {
		t.Fatalf("ask = %+v", got)
	}
	dir := filepath.Join(a.CgroupRoot, "dy-lse_1")

	down.Store(true)
	time.Sleep(3 * a.Every)
	if read(t, filepath.Join(dir, "memory.high")) != "67108864" {
		t.Error("the cap was lifted while the brokers were out of reach")
	}
	if got := ask(t, a.Socket, CapRequest{Lease: "lse_1"}); got.Error == "" {
		t.Errorf("a step started with no brokers to check its lease: %+v", got)
	}
	endStep(t, dir, "4096")
	kept := filepath.Join(a.Dir, pendingDir, "dy-lse_1.json")
	eventually(t, "keeping the peak", func() bool { _, err := os.Stat(kept); return err == nil })
	time.Sleep(3 * a.Every)
	if leases.peakNow() != 0 {
		t.Fatal("the peak reached brokers that were out of reach")
	}

	down.Store(false)
	eventually(t, "sending the peak", func() bool { return leases.peakNow() == 4096 })
	eventually(t, "forgetting the sent peak", func() bool { _, err := os.Stat(kept); return os.IsNotExist(err) })
}

// An agent that restarts finds the steps capped before it stopped, whose
// caps held all along, and records their peaks when they end.
func TestARestartedAgentWatchesItsSteps(t *testing.T) {
	leases := &heldLeases{}
	a := joinedAgent(t, leases, new(atomic.Bool))
	a.CgroupRoot = fakeCgroup(t, "memory\n")
	a.Socket = filepath.Join(t.TempDir(), "node.sock")
	dir := filepath.Join(a.CgroupRoot, "dy-lse_1")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "cgroup.events"), []byte("populated 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runAgent(t, a)
	endStep(t, dir, "2048")
	eventually(t, "recording the peak", func() bool { return leases.peakNow() == 2048 })
	if leases.withoutCaches {
		t.Error("the peak of a step that was not followed from its start is said to be without caches")
	}
}

// What a step used between the last look at it and its end is counted.
func TestAStepsLastUseIsCounted(t *testing.T) {
	dir := t.TempDir()
	step := stepPeak{dir: dir}
	looks := 0
	err := waitEmpty(t.Context(), dir, func() {
		_ = step.look()
		looks++
		endStep(t, dir, "4096")
	})
	if err != nil || looks != 1 || step.most().MemoryBytes != 0 {
		t.Fatalf("waited with %v, %d looks, %+v; want the end after one look that saw nothing", err, looks, step.most())
	}
	if err := step.count(); err != nil || step.most().MemoryBytes != 4096 {
		t.Errorf("counted %+v, %v, want 4096", step.most(), err)
	}
}
