package server

import (
	"crypto/tls"
	"crypto/x509"
	"log/slog"
	"net/url"
	"testing"
	"time"

	"github.com/spiffe/go-spiffe/v2/spiffeid"

	"github.com/marcelomatao/dispatchyard/internal/identity/machine"
	"github.com/marcelomatao/dispatchyard/internal/join"
	"github.com/marcelomatao/dispatchyard/internal/store/memory"
)

// The machines' port serves joins and renewals over TLS with the
// cluster's certificate; the zero Machines serves nothing.
func TestMachinesServeJoins(t *testing.T) {
	none, err := Machines{}.start(t.Context(), memory.New(), tls.Certificate{}, nil, slog.New(slog.DiscardHandler))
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
	var addr string
	m, err := Machines{Listen: "127.0.0.1:0", CA: ca, Ready: func(a string) { addr = a }}.start(
		t.Context(), memory.New(), pair, nil, slog.New(slog.DiscardHandler))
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
}
