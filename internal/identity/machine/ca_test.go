package machine

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"testing"
	"time"

	"github.com/spiffe/go-spiffe/v2/spiffeid"
)

var (
	td = spiffeid.RequireTrustDomainFromString("dy.example.test")
	t0 = time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC)
)

func newCA(t *testing.T, td spiffeid.TrustDomain) *CA {
	t.Helper()
	cert, key, err := GenerateCA(td, t0, 365*24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	ca, err := NewCA(td, cert, key)
	if err != nil {
		t.Fatal(err)
	}
	return ca
}

func request(t *testing.T, key any) *x509.CertificateRequest {
	t.Helper()
	der, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{}, key)
	if err != nil {
		t.Fatal(err)
	}
	csr, err := x509.ParseCertificateRequest(der)
	if err != nil {
		t.Fatal(err)
	}
	return csr
}

func issue(t *testing.T, ca *CA, id spiffeid.ID, ttl time.Duration) *x509.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := ca.Issue(request(t, key), id, t0, ttl)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return cert
}

// A machine's certificate names it, is for client authentication only,
// lasts as long as asked, and verifies until it expires, against its own
// CA only.
func TestIssueAndVerify(t *testing.T) {
	ca := newCA(t, td)
	id, _ := ID(td, "acme", "builder-1")
	cert := issue(t, ca, id, time.Hour)
	if len(cert.URIs) != 1 || cert.URIs[0].String() != id.String() || cert.IsCA ||
		len(cert.ExtKeyUsage) != 1 || cert.ExtKeyUsage[0] != x509.ExtKeyUsageClientAuth || !cert.NotAfter.Equal(t0.Add(time.Hour)) {
		t.Errorf("certificate: URIs %v, CA %v, uses %v, until %v", cert.URIs, cert.IsCA, cert.ExtKeyUsage, cert.NotAfter)
	}
	if got, err := ca.Verify([]*x509.Certificate{cert}, t0.Add(time.Minute)); err != nil || got != id {
		t.Errorf("Verify = %s, %v; want %s", got, err, id)
	}
	if _, err := ca.Verify([]*x509.Certificate{cert}, t0.Add(2*time.Hour)); !errors.Is(err, ErrInvalid) {
		t.Errorf("an expired certificate: %v, want ErrInvalid", err)
	}
	if _, err := newCA(t, td).Verify([]*x509.Certificate{cert}, t0.Add(time.Minute)); !errors.Is(err, ErrInvalid) {
		t.Errorf("another CA's certificate: %v, want ErrInvalid", err)
	}
}

// The CA issues only machines' IDs in its own trust domain, for keys of
// the kinds it allows, on requests signed by their own key.
func TestIssueRefuses(t *testing.T) {
	ca := newCA(t, td)
	ec, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	other := spiffeid.RequireFromString("spiffe://other.example.test/customer/acme/machine/builder-1")
	agent := spiffeid.RequireFromString("spiffe://dy.example.test/customer/acme/agent/build-bot")
	machine, _ := ID(td, "acme", "builder-1")
	for name, id := range map[string]spiffeid.ID{"another trust domain": other, "an agent's ID": agent} {
		if _, err := ca.Issue(request(t, ec), id, t0, time.Hour); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v, want ErrInvalid", name, err)
		}
	}
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ca.Issue(request(t, rsaKey), machine, t0, time.Hour); !errors.Is(err, ErrInvalid) {
		t.Errorf("an RSA key: %v, want ErrInvalid", err)
	}
	forged := request(t, ec)
	forged.Signature[len(forged.Signature)-1] ^= 1
	if _, err := ca.Issue(forged, machine, t0, time.Hour); !errors.Is(err, ErrInvalid) {
		t.Errorf("a request with a broken signature: %v, want ErrInvalid", err)
	}
	// No certificate outlives its CA.
	if cert := issue(t, ca, machine, 10*365*24*time.Hour); cert.NotAfter.After(t0.Add(365 * 24 * time.Hour)) {
		t.Errorf("a certificate until %v outlives its CA", cert.NotAfter)
	}
}

// A CA needs its own key and a certificate that may sign certificates.
func TestNewCARefuses(t *testing.T) {
	cert, _, err := GenerateCA(td, t0, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	_, otherKey, err := GenerateCA(td, t0, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := NewCA(td, cert, otherKey); !errors.Is(err, ErrInvalid) {
		t.Errorf("another CA's key: %v, want ErrInvalid", err)
	}
	if _, err := NewCA(td, []byte("not pem"), otherKey); !errors.Is(err, ErrInvalid) {
		t.Errorf("no certificate: %v, want ErrInvalid", err)
	}
}

// LoadCA takes its trust domain from the CA's certificate, and refuses a
// certificate that names none.
func TestLoadCA(t *testing.T) {
	cert, key, err := GenerateCA(td, t0, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	ca, err := LoadCA(cert, key)
	if err != nil || ca.TrustDomain() != td {
		t.Fatalf("LoadCA = %v, %v", ca, err)
	}
	if _, err := LoadCA([]byte("not pem"), key); !errors.Is(err, ErrInvalid) {
		t.Errorf("no certificate: %v, want ErrInvalid", err)
	}
	// A machine's certificate names a path, not a trust domain alone.
	leaf := issue(t, ca, mustID(t, "builder-1"), time.Hour)
	if _, err := LoadCA(pemOf(leaf.Raw), key); !errors.Is(err, ErrInvalid) {
		t.Errorf("a machine's certificate: %v, want ErrInvalid", err)
	}
}

func mustID(t *testing.T, name string) spiffeid.ID {
	t.Helper()
	id, err := ID(td, "acme", name)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func pemOf(der []byte) []byte {
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}
