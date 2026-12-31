package node

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/join"
	"github.com/marcelomatao/dispatchyard/internal/lease"
	"github.com/marcelomatao/dispatchyard/internal/resource"
	"github.com/marcelomatao/dispatchyard/internal/store/memory"
)

// heldLeases holds lse_1 on builder-1 of acme, capped at 64 MiB.
type heldLeases struct {
	mu      sync.Mutex
	started int
	peak    uint64
	// withoutCaches is what the last peak said of the caches.
	withoutCaches bool
	// pods are the pods of builder-1's running leases, and asked how
	// often they were read.
	pods  []lease.PodHeld
	asked int
	// memory is the cap StartOn answers; nil answers 64 MiB.
	memory *uint64
	// token is the start token the last start showed.
	token string
}

func (h *heldLeases) PodsOn(_ context.Context, c eventlog.CustomerID, machine string) ([]lease.PodHeld, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if c != "acme" || machine != "builder-1" {
		return nil, nil
	}
	h.asked++
	return slices.Clone(h.pods), nil
}

func (h *heldLeases) StartOn(_ context.Context, c eventlog.CustomerID, machine, id, token string) (lease.Lease, lease.Amounts, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.token = token
	if c != "acme" || machine != "builder-1" || id != "lse_1" {
		return lease.Lease{}, lease.Amounts{}, lease.ErrNoLease
	}
	h.started++
	if h.memory != nil {
		return lease.Lease{ID: id}, lease.Amounts{MemoryBytes: *h.memory}, nil
	}
	return lease.Lease{ID: id}, lease.Amounts{MemoryBytes: 64 << 20}, nil
}

func (h *heldLeases) Measured(_ context.Context, _ eventlog.CustomerID, _, _ string, peak uint64) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.peak = peak
	return nil
}

func (h *heldLeases) MeasuredUse(_ context.Context, _ eventlog.CustomerID, _, _ string, peak uint64) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.peak, h.withoutCaches = peak, true
	return nil
}

// joinedAgent is the agent of acme's builder-1, joined to a broker that
// serves the routes it calls, with leases, and drops every connection
// while down is set, as if out of reach.
func joinedAgent(t *testing.T, leases Leases, down *atomic.Bool) *Agent {
	t.Helper()
	return joinedAgentTo(t, leases, down, &recorder{})
}

// joinedAgentTo is joinedAgent, with the machine's reports going to rec.
func joinedAgentTo(t *testing.T, leases Leases, down *atomic.Bool, rec *recorder) *Agent {
	t.Helper()
	ca := newCA(t, td)
	joins, err := join.NewService(memory.New(), join.Options{CA: ca})
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.Handle(join.JoinPath, joins.Handler())
	mux.Handle(join.RenewPath, joins.Handler())
	mux.Handle(ReportPath, ReportHandler(ca, nil, rec))
	mux.Handle(StartPath, LeasesHandler(ca, nil, leases))
	mux.Handle(PeakPath, LeasesHandler(ca, nil, leases))
	if pods, ok := leases.(PodLeases); ok {
		mux.Handle(PodsPath, PodsHandler(ca, nil, pods))
	}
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
	code, _, err := joins.MakeCode(t.Context(), "acme", "person:root", "builder-1")
	if err != nil {
		t.Fatal(err)
	}
	id, err := (&join.Client{Broker: u, Roots: roots}).Join(t.Context(), code)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "node")
	if err := join.SaveIdentity(dir, id); err != nil {
		t.Fatal(err)
	}
	return &Agent{Broker: u, Roots: roots, Dir: dir, Every: time.Hour, Meter: fixedMeter{resource.Machine{
		Memory: resource.Amount{Total: 8000, Free: 3000},
	}}}
}

// ask sends req on the socket and returns the answer.
func ask(t *testing.T, socket string, req CapRequest) CapAnswer {
	t.Helper()
	var d net.Dialer
	conn, err := d.DialContext(t.Context(), "unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if err := json.NewEncoder(conn).Encode(req); err != nil {
		t.Fatal(err)
	}
	var a CapAnswer
	if err := json.NewDecoder(conn).Decode(&a); err != nil {
		t.Fatal(err)
	}
	return a
}

// A process that asks on the agent's socket is capped, by the kernel's
// word for which process it is, under a lease granted on this machine,
// and its step's peak is recorded once its cgroup is empty. A lease of
// another machine is refused, and no cgroup is made for it.
func TestTheAgentCapsTheProcessThatAsks(t *testing.T) {
	leases := &heldLeases{}
	a := joinedAgent(t, leases, new(atomic.Bool))
	a.CgroupRoot = fakeCgroup(t, "memory\n")
	a.Socket = filepath.Join(t.TempDir(), "node.sock")
	a.madeCgroup = func(dir string) {
		_ = os.WriteFile(filepath.Join(dir, "cgroup.events"), []byte("populated 1\n"), 0o600)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- a.Run(ctx) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("Run = %v", err)
		}
	}()
	// The socket is made, then opened to every user: wait for both.
	for i := 0; i < 100; i++ {
		if info, err := os.Stat(a.Socket); err == nil && info.Mode().Perm() == 0o666 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if info, err := os.Stat(a.Socket); err != nil || info.Mode().Perm() != 0o666 {
		t.Fatalf("the socket: %v, %v", info, err)
	}

	got := ask(t, a.Socket, CapRequest{Lease: "lse_1", StartToken: "lst_1"})
	if got.Error != "" || got.MemoryBytes != 64<<20 {
		t.Fatalf("ask = %+v", got)
	}
	leases.mu.Lock()
	if leases.token != "lst_1" {
		t.Errorf("the broker was shown start token %q, want the step's", leases.token)
	}
	leases.mu.Unlock()
	dir := filepath.Join(a.CgroupRoot, "dy-lse_1")
	if read(t, filepath.Join(dir, "memory.high")) != strconv.Itoa(64<<20) ||
		read(t, filepath.Join(dir, "cgroup.procs")) != strconv.Itoa(os.Getpid()) {
		t.Errorf("the cgroup does not hold this process at the cap")
	}
	if got := ask(t, a.Socket, CapRequest{Lease: "lse_other"}); got.Error == "" {
		t.Errorf("another machine's lease was capped: %+v", got)
	}
	if _, err := os.Stat(filepath.Join(a.CgroupRoot, "dy-lse_other")); err == nil {
		t.Error("a cgroup was made for a lease that was refused")
	}
	if got := ask(t, a.Socket, CapRequest{Lease: "../x"}); got.Error == "" {
		t.Errorf("a lease id that is not one was capped: %+v", got)
	}

	// The step ends: its peak is recorded and its cgroup removed.
	if err := os.WriteFile(filepath.Join(dir, "memory.peak"), []byte("777\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "cgroup.events"), []byte("populated 0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		leases.mu.Lock()
		p := leases.peak
		leases.mu.Unlock()
		if p == 777 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	leases.mu.Lock()
	defer leases.mu.Unlock()
	if leases.peak != 777 || leases.started != 1 {
		t.Errorf("peak %d after %d starts", leases.peak, leases.started)
	}
}

// A broker that answers a cap below the agent's own floor, 0 included,
// does not hold the step there: the agent writes its floor, and says so
// in its answer. A cap above the floor is written as answered.
func TestTheAgentNeverCapsBelowItsFloor(t *testing.T) {
	for _, tc := range []struct {
		answered, want uint64
	}{
		{0, 32 << 20},
		{1, 32 << 20},
		{4096, 32 << 20},
		{32 << 20, 32 << 20},
		{96 << 20, 96 << 20},
	} {
		t.Run(strconv.FormatUint(tc.answered, 10), func(t *testing.T) {
			leases := &heldLeases{memory: &tc.answered}
			a := joinedAgent(t, leases, new(atomic.Bool))
			a.MinCap = 32 << 20
			a.CgroupRoot = fakeCgroup(t, "memory\n")
			a.Socket = filepath.Join(t.TempDir(), "node.sock")
			a.madeCgroup = func(dir string) {
				_ = os.WriteFile(filepath.Join(dir, "cgroup.events"), []byte("populated 1\n"), 0o600)
			}
			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan error, 1)
			go func() { done <- a.Run(ctx) }()
			defer func() {
				cancel()
				if err := <-done; err != nil {
					t.Errorf("Run = %v", err)
				}
			}()
			for i := 0; i < 100; i++ {
				if info, err := os.Stat(a.Socket); err == nil && info.Mode().Perm() == 0o666 {
					break
				}
				time.Sleep(10 * time.Millisecond)
			}
			got := ask(t, a.Socket, CapRequest{Lease: "lse_1"})
			if got.Error != "" || got.MemoryBytes != tc.want {
				t.Fatalf("ask = %+v, want held at %d", got, tc.want)
			}
			high := read(t, filepath.Join(a.CgroupRoot, "dy-lse_1", "memory.high"))
			if high != strconv.FormatUint(tc.want, 10) {
				t.Errorf("memory.high = %s, want %d", high, tc.want)
			}
		})
	}
}

// With a socket group, only that group's members may ask: the socket is
// the group's, and open to its owner and the group alone. A member is
// capped as before.
func TestTheSocketCanBeKeptToAGroup(t *testing.T) {
	leases := &heldLeases{}
	a := joinedAgent(t, leases, new(atomic.Bool))
	a.CgroupRoot = fakeCgroup(t, "memory\n")
	a.Socket = filepath.Join(t.TempDir(), "node.sock")
	gid := os.Getgid()
	a.SocketGroup = &gid
	a.madeCgroup = func(dir string) {
		_ = os.WriteFile(filepath.Join(dir, "cgroup.events"), []byte("populated 1\n"), 0o600)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- a.Run(ctx) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("Run = %v", err)
		}
	}()
	var info os.FileInfo
	for i := 0; i < 100; i++ {
		var err error
		if info, err = os.Stat(a.Socket); err == nil && info.Mode().Perm() == 0o660 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if info.Mode().Perm() != 0o660 || !ok || int(st.Gid) != gid {
		t.Fatalf("the socket: mode %v, %+v; want 0660 and group %d", info.Mode().Perm(), info.Sys(), gid)
	}
	if got := ask(t, a.Socket, CapRequest{Lease: "lse_1"}); got.Error != "" {
		t.Errorf("a member's ask = %+v", got)
	}
}
