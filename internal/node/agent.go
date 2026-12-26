package node

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"path/filepath"
	"sync"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/join"
	"github.com/marcelomatao/dispatchyard/internal/resource"
)

// DefaultEvery is how often the agent reports by default.
const DefaultEvery = 15 * time.Second

// Agent is the node agent: it reports the machine's room to the brokers,
// keeps its certificate renewed and, on its socket, caps the processes that
// ask to be capped under their leases. It runs nothing and stops nothing.
type Agent struct {
	// Broker is the brokers' machines' address, https://host:port.
	Broker *url.URL
	// Roots checks the brokers' TLS certificate; nil means the system's.
	Roots *x509.CertPool
	// Dir is the folder of the machine's identity, as node join saved it.
	Dir string
	// Meter measures the machine.
	Meter interface {
		Measure(ctx context.Context) (resource.Machine, error)
	}
	// Every is how often it reports; zero means DefaultEvery.
	Every time.Duration
	// Socket, when set, is the unix socket dispatchyard exec asks on to
	// cap the step it is about to become, in a cgroup under CgroupRoot, a
	// cgroup v2 folder the agent owns.
	Socket, CgroupRoot string
	// SocketGroup, when set, is the group id whose members alone may use
	// Socket; nil lets every local user use it.
	SocketGroup *int
	// PodsRoot, when set, is the cgroup v2 folder that holds the pods the
	// kubelet runs on this Kubernetes node: the agent holds each of its
	// leases' pods at the lease's memory there.
	PodsRoot string
	// StepPods, needed with PodsRoot, says which pods run steps: the agent
	// holds no other, whatever pod a broker names.
	StepPods StepPods
	// MinCap is the least memory, in bytes, the agent holds a step at,
	// whatever cap the broker answers: a lower one is raised to it, so a
	// broker cannot hold a step at a crawl. Zero means DefaultMinCap.
	MinCap uint64
	// Logger receives what fails. Nil discards it.
	Logger *slog.Logger

	mu sync.Mutex
	id *join.Identity
	hc *http.Client
	// madeCgroup is the kernel's part in tests: see cgroups.made.
	madeCgroup func(dir string)
}

// DefaultMinCap is the least memory a step is held at when the agent is
// given no MinCap: 64 MiB.
const DefaultMinCap = 64 << 20

// minCap is the least memory a step is held at.
func (a *Agent) minCap() uint64 {
	if a.MinCap == 0 {
		return DefaultMinCap
	}
	return a.MinCap
}

// atLeast is the cap the agent writes for one the broker answered: never
// below the agent's own floor, which the broker does not set.
func (a *Agent) atLeast(memoryBytes uint64) uint64 {
	return max(memoryBytes, a.minCap())
}

// Run reports the machine's room every a.Every and renews its certificate
// until ctx is done, and then returns nil. A failed report is logged and
// the next one goes as planned. It returns join.ErrExpired when the
// certificate expired before it could renew it.
func (a *Agent) Run(ctx context.Context) error {
	log := a.Logger
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	id, err := join.LoadIdentity(a.Dir)
	if err != nil {
		return err
	}
	a.setIdentity(id)
	// One client for every report; each connection presents the identity
	// that is current when it opens.
	a.hc = &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{
		MinVersion: tls.VersionTLS13, RootCAs: a.Roots,
		GetClientCertificate: func(*tls.CertificateRequestInfo) (*tls.Certificate, error) {
			a.mu.Lock()
			defer a.mu.Unlock()
			cert := a.id.TLS()
			return &cert, nil
		},
	}}}
	defer a.hc.CloseIdleConnections()
	every := a.Every
	if every == 0 {
		every = DefaultEvery
	}
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	renewed := make(chan error, 1)
	go func() {
		renewed <- join.KeepRenewed(ctx, &join.Client{Broker: a.Broker, Roots: a.Roots}, a.Dir, join.RenewOptions{
			Renewed: a.setIdentity, Logger: log,
		})
		stop()
	}()
	flush := func() {}
	if a.Socket != "" {
		groups, err := openCgroups(a.CgroupRoot)
		if err != nil {
			return err
		}
		groups.made = a.madeCgroup
		ln, err := listenCaps(ctx, a.Socket, a.SocketGroup)
		if err != nil {
			return err
		}
		if a.SocketGroup == nil {
			log.WarnContext(ctx, "every local user can ask on the node agent's socket; give it a group to limit it",
				"socket", a.Socket)
		}
		kept, err := newPending(a.Dir, log)
		if err != nil {
			return err
		}
		caps := &capServer{agent: a, groups: groups, pending: kept, log: log}
		flush = func() { kept.flush(ctx, a.sendPeak) }
		served := make(chan struct{})
		go func() {
			caps.serve(ctx, ln)
			close(served)
		}()
		defer func() { <-served }()
	}
	if a.PodsRoot != "" {
		if a.StepPods == nil {
			return ErrNoStepPods
		}
		if err := podsRootOK(a.PodsRoot); err != nil {
			return err
		}
		kept, err := newPending(filepath.Join(a.Dir, "pods"), log)
		if err != nil {
			return err
		}
		pods := &podHolder{root: a.PodsRoot, agent: a, pending: kept, log: log, held: map[string]*heldPod{}, refused: map[string]bool{}}
		held := make(chan struct{})
		go func() {
			pods.run(ctx)
			close(held)
		}()
		defer func() { <-held }()
	}
	tick := time.NewTicker(every)
	defer tick.Stop()
	for {
		if err := a.report(ctx); err != nil && ctx.Err() == nil {
			log.WarnContext(ctx, "report the machine's room", "err", err)
		}
		// The peaks the brokers could not take before, such as in an
		// outage.
		flush()
		select {
		case <-ctx.Done():
			return <-renewed
		case <-tick.C:
		}
	}
}

// setIdentity makes id the one new connections present, and closes the
// idle ones, which present the one before.
func (a *Agent) setIdentity(id *join.Identity) {
	a.mu.Lock()
	a.id = id
	hc := a.hc
	a.mu.Unlock()
	if hc != nil {
		hc.CloseIdleConnections()
	}
}

// report measures the machine and posts the report.
func (a *Agent) report(ctx context.Context) error {
	m, err := a.Meter.Measure(ctx)
	if err != nil {
		return err
	}
	return a.post(ctx, ReportPath, Report{Memory: m.Memory, Disk: m.Disk, CPU: m.CPU, GPUs: m.GPUs}, nil)
}

// post sends in as JSON to the brokers' path, with the machine's current
// certificate, and decodes the answer into out unless it is nil. An answer
// other than 200 or 204 is an error that carries the brokers' message and
// its status.
func (a *Agent) post(ctx context.Context, path string, in, out any) error {
	b, err := json.Marshal(in)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.Broker.ResolveReference(&url.URL{Path: path}).String(),
		bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	return a.do(req, out)
}

// get reads the brokers' path, as post does.
func (a *Agent) get(ctx context.Context, path string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.Broker.ResolveReference(&url.URL{Path: path}).String(), nil)
	if err != nil {
		return err
	}
	return a.do(req, out)
}

func (a *Agent) do(req *http.Request, out any) error {
	resp, err := a.hc.Do(req)
	if err != nil {
		return fmt.Errorf("node: reach the broker: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxReport))
	if err != nil {
		return fmt.Errorf("node: read the broker's answer: %w", err)
	}
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusNoContent {
		var e struct{ Error string }
		_ = json.Unmarshal(raw, &e)
		return &RefusedError{Status: resp.StatusCode, Message: e.Error}
	}
	if out != nil {
		return json.Unmarshal(raw, out)
	}
	return nil
}

// RefusedError is the brokers' refusal of a node agent's call.
type RefusedError struct {
	Status  int
	Message string
}

func (e *RefusedError) Error() string {
	return fmt.Sprintf("node: the broker refused (%d): %s", e.Status, e.Message)
}
