package server

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"log/slog"
	"net/http"
	"net/url"
	"path/filepath"
	"testing"
	"time"

	"github.com/spiffe/go-spiffe/v2/spiffeid"

	"github.com/marcelomatao/dispatchyard/internal/identity/kubenode"
	"github.com/marcelomatao/dispatchyard/internal/identity/kubenode/kubenodetest"
	"github.com/marcelomatao/dispatchyard/internal/identity/machine"
	"github.com/marcelomatao/dispatchyard/internal/join"
	"github.com/marcelomatao/dispatchyard/internal/lease"
	"github.com/marcelomatao/dispatchyard/internal/node"
	"github.com/marcelomatao/dispatchyard/internal/resource"
	"github.com/marcelomatao/dispatchyard/internal/store/memory"
)

// The machines' port serves joins and renewals over TLS with the
// cluster's certificate; the zero Machines serves nothing.
func TestMachinesServeJoins(t *testing.T) {
	none, err := Machines{}.start(t.Context(), memory.New(), tls.Certificate{}, nil, lease.Policy{}, slog.New(slog.DiscardHandler))
	if err != nil || none.joins != nil || none.stop(t.Context()) != nil {
		t.Fatalf("the zero Machines: %+v, %v", none, err)
	}

	certFile, keyFile, cert := writeTestCert(t)
	pair, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		t.Fatal(err)
	}
	td := spiffeid.RequireTrustDomainFromString("dy.example.test")
	caCert, caKey, err := machine.GenerateCA(td, time.Now(), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	ca, err := machine.NewCA(td, caCert, caKey)
	if err != nil {
		t.Fatal(err)
	}
	east := kubenodetest.New(t, "east", "acme")
	nodes, err := kubenode.New([]kubenode.Cluster{east.Cluster}, nil)
	if err != nil {
		t.Fatal(err)
	}
	var addr string
	store := memory.New()
	m, err := Machines{Listen: "127.0.0.1:0", CA: ca, Nodes: nodes, Ready: func(a string) { addr = a }}.start(
		t.Context(), store, pair, nil, lease.Policy{}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := m.stop(t.Context()); err != nil {
			t.Error(err)
		}
	}()
	code, _, err := m.joins.MakeCode(t.Context(), "acme", "person:root", "builder-1")
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(cert)
	c := &join.Client{Broker: &url.URL{Scheme: "https", Host: addr}, Roots: roots}
	id, err := c.Join(t.Context(), code)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Renew(t.Context(), id); err != nil {
		t.Errorf("Renew: %v", err)
	}
	if n, err := c.JoinNode(t.Context(), east.Token(t, "node-1", time.Now())); err != nil ||
		n.SPIFFEID != "spiffe://dy.example.test/customer/acme/machine/node-1" {
		t.Errorf("JoinNode: %+v, %v", n, err)
	}
	// The lease routes are served: a lease this machine does not hold is
	// not found.
	hc := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{
		MinVersion: tls.VersionTLS13, RootCAs: roots, Certificates: []tls.Certificate{id.TLS()},
	}}}
	defer hc.CloseIdleConnections()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "https://"+addr+"/machines/v1/leases/lse_none/start", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := hc.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("start of a lease the machine does not hold: %d, want 404", resp.StatusCode)
	}
	dir := filepath.Join(t.TempDir(), "node")
	if err := join.SaveIdentity(dir, id); err != nil {
		t.Fatal(err)
	}
	// The machine renewed: the agent's saved identity is the older one,
	// which still reports until it expires.
	agent := &node.Agent{Broker: c.Broker, Roots: roots, Dir: dir, Every: 10 * time.Millisecond,
		Meter: fixedMeter{}}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- agent.Run(ctx) }()
	res := resource.NewService(store, nil)
	deadline := time.Now().Add(5 * time.Second)
	var reported bool
	for !reported && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
		if err := res.Read(t.Context(), "acme", func(v *resource.View) {
			for _, m := range v.Machines() {
				reported = reported || (m.Name == "builder-1" && m.ReportedBy == "machine:builder-1" && m.Memory.Total > 0)
			}
		}); err != nil {
			t.Fatal(err)
		}
	}
	cancel()
	if err := <-done; err != nil {
		t.Errorf("the agent stopped with %v", err)
	}
	if !reported {
		t.Error("the agent's report is not on the machines' view")
	}
}

// fixedMeter measures the same room each time, on any system.
type fixedMeter struct{}

func (fixedMeter) Measure(context.Context) (resource.Machine, error) {
	return resource.Machine{Memory: resource.Amount{Total: 8 << 30, Free: 4 << 30}}, nil
}
