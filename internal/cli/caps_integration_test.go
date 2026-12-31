//go:build integration

package cli

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/spiffe/go-spiffe/v2/spiffeid"

	"github.com/marcelomatao/dispatchyard/internal/agentsession"
	"github.com/marcelomatao/dispatchyard/internal/identity/machine"
	"github.com/marcelomatao/dispatchyard/internal/join"
	"github.com/marcelomatao/dispatchyard/internal/lease"
	"github.com/marcelomatao/dispatchyard/internal/node"
	"github.com/marcelomatao/dispatchyard/internal/resource"
	"github.com/marcelomatao/dispatchyard/internal/store/memory"
)

// capTestCgroupEnv names a cgroup v2 folder, with the memory controller,
// that the test may make cgroups in and move its own processes into. CI's
// caps job makes one; elsewhere the test skips.
const capTestCgroupEnv = "DISPATCHYARD_TEST_CGROUP"

// capTestMemory is the test step's cap.
const capTestMemory = 64 << 20

// TestMemoryHogHelper is a step that tries to use far more memory than
// its cap, in a process of its own; it does nothing in a plain test run.
func TestMemoryHogHelper(t *testing.T) {
	if os.Getenv("DY_MEMORY_HOG") != "1" {
		return
	}
	var held [][]byte
	for i := 1; i <= 128; i++ {
		b := make([]byte, 4<<20)
		for j := range b {
			b[j] = byte(j)
		}
		held = append(held, b)
		fmt.Printf("allocated %d MiB\n", 4*i)
	}
	fmt.Println("allocated all", len(held))
	time.Sleep(time.Hour)
}

// capsWorld is a broker's machines' port on a log in memory, a lease
// granted on builder-1, and builder-1's node agent capping steps under the
// test's cgroup folder. While down is set, the port drops every
// connection, as if out of reach.
type capsWorld struct {
	leases *lease.Service
	rooms  *resource.Service
	lease  lease.Lease
	socket string
	root   string
	agent  *node.Agent
}

func newCapsWorld(t *testing.T, down *atomic.Bool) *capsWorld {
	t.Helper()
	root := os.Getenv(capTestCgroupEnv)
	if root == "" {
		t.Skipf("%s is not set; the CI caps job makes a cgroup v2 folder for this test", capTestCgroupEnv)
	}
	ctx := t.Context()
	store := memory.New()
	policy := lease.DefaultPolicy()
	policy.Floors["test"] = lease.Amounts{MemoryBytes: capTestMemory}
	leases := lease.NewService(store, lease.Options{Policy: policy})

	// The broker's machines' port, with the machine CA.
	td := spiffeid.RequireTrustDomainFromString("dy.example.test")
	caCert, caKey, err := machine.GenerateCA(td, time.Now(), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	ca, err := machine.NewCA(td, caCert, caKey)
	if err != nil {
		t.Fatal(err)
	}
	rooms := resource.NewService(store, nil)
	joins, err := join.NewService(store, join.Options{CA: ca})
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.Handle(join.JoinPath, joins.Handler())
	mux.Handle(join.RenewPath, joins.Handler())
	mux.Handle(node.ReportPath, node.ReportHandler(ca, nil, rooms))
	mux.Handle(node.StartPath, node.LeasesHandler(ca, nil, leases))
	mux.Handle(node.PeakPath, node.LeasesHandler(ca, nil, leases))
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if down.Load() {
			if conn, _, err := http.NewResponseController(w).Hijack(); err == nil {
				_ = conn.Close()
			}
			return
		}
		mux.ServeHTTP(w, r)
	}))
	srv.TLS = &tls.Config{MinVersion: tls.VersionTLS13, ClientAuth: tls.RequestClientCert}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(srv.Certificate())

	// A lease granted on builder-1, which has room.
	if err := rooms.ReportMachine(ctx, "acme", "machine:builder-1", resource.Machine{
		Name: "builder-1", Memory: resource.Amount{Total: 64 << 30, Free: 60 << 30},
		Disk: resource.Amount{Total: 1 << 40, Free: 1 << 39}, CPU: resource.Amount{Total: 8000, Free: 8000},
	}); err != nil {
		t.Fatal(err)
	}
	sess, err := agentsession.New(store, agentsession.Options{}).Register(ctx,
		agentsession.Agent{Customer: "acme", Name: "build-bot", Owner: "ops"}, "")
	if err != nil {
		t.Fatal(err)
	}
	l, err := leases.Request(ctx, lease.Holder{Customer: "acme", SessionID: sess.ID, Agent: "build-bot", Owner: "ops"},
		lease.Step{Kind: "test", Repo: "dispatchyard", Command: "make test"}, lease.Amounts{})
	if err != nil || l.State != lease.Granted || l.Machine != "builder-1" {
		t.Fatalf("the lease: %+v, %v", l, err)
	}

	// builder-1 joins, and its agent caps steps under root.
	code, _, err := joins.MakeCode(ctx, "acme", "person:root", "builder-1")
	if err != nil {
		t.Fatal(err)
	}
	id, err := (&join.Client{Broker: u, Roots: roots}).Join(ctx, code)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "node")
	if err := join.SaveIdentity(dir, id); err != nil {
		t.Fatal(err)
	}
	socket := filepath.Join(t.TempDir(), "node.sock")
	agent := &node.Agent{Broker: u, Roots: roots, Dir: dir, Every: 200 * time.Millisecond, Socket: socket, CgroupRoot: root,
		Meter: node.NewMeter(t.TempDir(), nil)}
	agentCtx, stopAgent := context.WithCancel(ctx)
	agentDone := make(chan error, 1)
	go func() { agentDone <- agent.Run(agentCtx) }()
	t.Cleanup(func() {
		stopAgent()
		if err := <-agentDone; err != nil {
			t.Errorf("the node agent: %v", err)
		}
	})
	for i := 0; i < 100; i++ {
		// Its file is there a moment before it answers.
		if conn, err := (&net.Dialer{}).DialContext(ctx, "unix", socket); err == nil {
			_ = conn.Close()
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	return &capsWorld{leases: leases, rooms: rooms, lease: l, socket: socket, root: root, agent: agent}
}

// startStep starts the memory hog through dispatchyard exec under w's
// lease, in a process of its own, and returns it and its output.
func (w *capsWorld) startStep(t *testing.T) (*exec.Cmd, *strings.Builder) {
	t.Helper()
	args, err := json.Marshal([]string{"exec", "--lease", w.lease.ID, "--socket", w.socket, "--",
		os.Args[0], "-test.run=^TestMemoryHogHelper$"})
	if err != nil {
		t.Fatal(err)
	}
	step := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestExecHelperProcess$") //nolint:gosec // the test binary
	step.Env = append(os.Environ(), "DY_EXEC_HELPER=1", "DY_EXEC_ARGS="+string(args), "DY_MEMORY_HOG=1")
	out := new(strings.Builder)
	step.Stdout, step.Stderr = out, out
	if err := step.Start(); err != nil {
		t.Fatal(err)
	}
	return step, out
}

// cgroup is the folder of w's lease's cgroup.
func (w *capsWorld) cgroup() string { return filepath.Join(w.root, "dy-"+w.lease.ID) }

// most is the most memory the step held in memory over d, by its cgroup.
func (w *capsWorld) most(d time.Duration) uint64 {
	var most uint64
	for deadline := time.Now().Add(d); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		b, err := os.ReadFile(filepath.Join(w.cgroup(), "memory.current")) //nolint:gosec // the test's cgroup
		if err == nil {
			n, _ := strconv.ParseUint(strings.TrimSpace(string(b)), 10, 64)
			most = max(most, n)
		}
	}
	return most
}

// peak is the lease's peak in the log, or nil.
func (w *capsWorld) peak(t *testing.T) *uint64 {
	t.Helper()
	var p *uint64
	if err := w.leases.Read(t.Context(), "acme", func(v *lease.View) {
		got, _ := v.Lease(w.lease.ID)
		p = got.Peak
	}); err != nil {
		t.Fatal(err)
	}
	return p
}

// reported is the step's memory use in builder-1's latest report, or 0.
func (w *capsWorld) reported(t *testing.T) uint64 {
	t.Helper()
	var n uint64
	if err := w.rooms.Read(t.Context(), "acme", func(v *resource.View) {
		m, _ := v.Machine("builder-1")
		for _, s := range m.Steps {
			if s.LeaseID == w.lease.ID {
				n = s.MemoryBytes
			}
		}
	}); err != nil {
		t.Fatal(err)
	}
	return n
}

// TestIntegrationCapsHoldAStepAtItsCap runs a step through dispatchyard
// exec under a lease granted on this machine, with the node agent capping
// it in a real cgroup: the step tries to use eight times its cap and is
// held at the cap, the machine's report holds what it uses, and once it
// ends its peak is in the log.
func TestIntegrationCapsHoldAStepAtItsCap(t *testing.T) {
	w := newCapsWorld(t, new(atomic.Bool))
	step, out := w.startStep(t)
	most := w.most(8 * time.Second)
	if most == 0 {
		t.Fatalf("the step's cgroup never held it:\n%s", out.String())
	}
	if most > capTestMemory+capTestMemory/4 {
		t.Errorf("the step used %d bytes, over its cap of %d", most, capTestMemory)
	}
	// It holds plain memory, not caches, so its reported use is near the cap.
	if n := w.reported(t); n < capTestMemory/2 || n > capTestMemory+capTestMemory/4 {
		t.Errorf("the machine reports that the step uses %d bytes, want near its cap of %d", n, capTestMemory)
	}
	// Where the machine has swap, the step may still reach all it asked
	// for, swapped out: what it holds in memory stays at the cap.
	b, _ := os.ReadFile(filepath.Join(w.cgroup(), "memory.events")) //nolint:gosec // the test's cgroup
	if !strings.Contains(string(b), "high ") || strings.Contains(string(b), "high 0\n") {
		t.Errorf("the cgroup never held the step at memory.high: %s", b)
	}
	// The owner stops the step; the agent records its peak.
	_ = step.Process.Kill()
	_ = step.Wait()
	var peak *uint64
	for deadline := time.Now().Add(10 * time.Second); peak == nil && time.Now().Before(deadline); {
		time.Sleep(100 * time.Millisecond)
		peak = w.peak(t)
	}
	if peak == nil || *peak == 0 || *peak > capTestMemory+capTestMemory/4 {
		t.Errorf("the step's peak in the log: %v, want at most about %d:\n%s", peak, capTestMemory, out.String())
	}
	if _, err := os.Stat(w.cgroup()); err == nil {
		t.Error("the step's cgroup is still there after it ended")
	}
}

// TestIntegrationCapsThroughAnOutage cuts the brokers off mid-step: the
// step stays at its cap while they are out of reach, its peak is kept
// when it ends, and it reaches the log once they are back.
func TestIntegrationCapsThroughAnOutage(t *testing.T) {
	down := new(atomic.Bool)
	w := newCapsWorld(t, down)
	step, out := w.startStep(t)
	if w.most(2*time.Second) == 0 {
		t.Fatalf("the step's cgroup never held it:\n%s", out.String())
	}
	down.Store(true)
	if most := w.most(5 * time.Second); most == 0 || most > capTestMemory+capTestMemory/4 {
		t.Errorf("out of reach, the step used %d bytes; its cap is %d", most, capTestMemory)
	}
	_ = step.Process.Kill()
	_ = step.Wait()
	kept := filepath.Join(w.agent.Dir, "pending", "dy-"+w.lease.ID+".json")
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		if _, err := os.Stat(kept); err == nil {
			break
		}
	}
	if _, err := os.Stat(kept); err != nil {
		t.Fatalf("the step's peak was not kept: %v", err)
	}
	if w.peak(t) != nil {
		t.Fatal("the peak reached brokers that were out of reach")
	}
	down.Store(false)
	var peak *uint64
	for deadline := time.Now().Add(10 * time.Second); peak == nil && time.Now().Before(deadline); {
		time.Sleep(100 * time.Millisecond)
		peak = w.peak(t)
	}
	if peak == nil || *peak == 0 {
		t.Errorf("the kept peak never reached the log")
	}
}
