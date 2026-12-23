package node

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/join"
	"github.com/marcelomatao/dispatchyard/internal/resource"
	"github.com/marcelomatao/dispatchyard/internal/store/memory"
)

type fixedMeter struct{ m resource.Machine }

func (f fixedMeter) Measure(context.Context) (resource.Machine, error) { return f.m, nil }

// A joined machine's agent reports its room again and again with its own
// certificate, and stops when told.
func TestAgentReports(t *testing.T) {
	ca := newCA(t, td)
	joins, err := join.NewService(memory.New(), join.Options{CA: ca})
	if err != nil {
		t.Fatal(err)
	}
	rec := &recorder{}
	mux := http.NewServeMux()
	mux.Handle("/machines/v1/join", joins.Handler())
	mux.Handle("/machines/v1/renew", joins.Handler())
	mux.Handle(ReportPath, ReportHandler(ca, nil, rec))
	srv := httptest.NewUnstartedServer(mux)
	srv.TLS = &tls.Config{MinVersion: tls.VersionTLS13, ClientAuth: tls.RequestClientCert}
	srv.StartTLS()
	defer srv.Close()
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
	a := &Agent{Broker: u, Roots: roots, Dir: dir, Every: 10 * time.Millisecond, Meter: fixedMeter{resource.Machine{
		Memory: resource.Amount{Total: 8000, Free: 3000}, CPU: resource.Amount{Total: 1000, Free: 500},
	}}}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- a.Run(ctx) }()
	deadline := time.Now().Add(5 * time.Second)
	for {
		rec.mu.Lock()
		n := len(rec.got)
		rec.mu.Unlock()
		if n >= 3 || time.Now().After(deadline) {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	if err := <-done; err != nil {
		t.Errorf("Run = %v", err)
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if len(rec.got) < 3 || rec.got[0].Name != "builder-1" || rec.got[0].Memory.Free != 3000 || rec.of[0] != "acme" {
		t.Errorf("reports %+v in %v", rec.got, rec.of)
	}
}

// An agent with no identity in its folder does not start.
func TestAgentNeedsAnIdentity(t *testing.T) {
	a := &Agent{Broker: &url.URL{Scheme: "https", Host: "127.0.0.1:1"}, Dir: t.TempDir(), Meter: fixedMeter{}}
	if err := a.Run(t.Context()); err == nil {
		t.Error("Run with no identity = nil")
	}
}
