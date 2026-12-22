package join

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"
)

// broker serves s's routes over TLS, asking for client certificates, and
// returns a client for it.
func broker(t *testing.T, s *Service) *Client {
	t.Helper()
	srv := httptest.NewUnstartedServer(s.Handler())
	srv.TLS = &tls.Config{MinVersion: tls.VersionTLS13, ClientAuth: tls.RequestClientCert}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(srv.Certificate())
	return &Client{Broker: u, Roots: roots}
}

func refused(err error, status int) bool {
	var r *RefusedError
	return errors.As(err, &r) && r.Status == status
}

// A node agent joins with a code over HTTPS, then renews with its
// certificate over mutual TLS; a reused code, an expired certificate and
// none at all are refused.
func TestClientJoinsAndRenews(t *testing.T) {
	s, clk := newService(t)
	c := broker(t, s)
	code, _, err := s.MakeCode(t.Context(), "acme", "user:ana", "builder-1")
	if err != nil {
		t.Fatal(err)
	}
	id, err := c.Join(t.Context(), code)
	if err != nil {
		t.Fatal(err)
	}
	ca, err := parsePEMCert(string(s.opts.CA.CertPEM()))
	if err != nil {
		t.Fatal(err)
	}
	if id.SPIFFEID != "spiffe://dy.example.test/customer/acme/machine/builder-1" || !id.CA.Equal(ca) {
		t.Errorf("joined as %s", id.SPIFFEID)
	}
	if _, err := c.Join(t.Context(), code); !refused(err, http.StatusForbidden) {
		t.Errorf("a reused code: %v, want 403", err)
	}
	clk.now = clk.now.Add(30 * time.Minute)
	next, err := c.Renew(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	if next.Key.Equal(id.Key) || next.SPIFFEID != id.SPIFFEID {
		t.Errorf("the renewal kept the key or changed the machine: %s", next.SPIFFEID)
	}
	clk.now = next.Cert.NotAfter.Add(time.Second)
	if _, err := c.Renew(t.Context(), next); !refused(err, http.StatusBadRequest) {
		t.Errorf("an expired certificate: %v, want 400", err)
	}
	if _, err := (&Client{Broker: c.Broker, Roots: c.Roots}).trade(t.Context(), RenewPath, nil,
		func(csr string) any { return RenewRequest{CSR: csr} }); !refused(err, http.StatusUnauthorized) {
		t.Errorf("no certificate: %v, want 401", err)
	}
}
