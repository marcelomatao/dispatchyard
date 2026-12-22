package join

import (
	"crypto/x509"
	"errors"
	"testing"
	"time"

	"github.com/spiffe/go-spiffe/v2/spiffeid"

	"github.com/marcelomatao/dispatchyard/internal/identity/machine"
)

// A machine renews with its latest certificate while it is valid; an
// expired certificate, an older one, another trust domain's or one for a
// machine that never joined cannot renew.
func TestRenew(t *testing.T) {
	s, clk := newService(t)
	code, _, err := s.MakeCode(t.Context(), "acme", "user:ana", "builder-1")
	if err != nil {
		t.Fatal(err)
	}
	der, id, err := s.Join(t.Context(), code, csr(t))
	if err != nil {
		t.Fatal(err)
	}
	first := parse(t, der)
	clk.now = clk.now.Add(30 * time.Minute)
	der, got, err := s.Renew(t.Context(), []*x509.Certificate{first}, csr(t))
	if err != nil || got != id {
		t.Fatalf("Renew = %s, %v", got, err)
	}
	second := parse(t, der)
	if !second.NotAfter.Equal(clk.now.Add(DefaultCertTTL)) {
		t.Errorf("the renewed certificate lasts until %v", second.NotAfter)
	}
	if _, _, err := s.Renew(t.Context(), []*x509.Certificate{first}, csr(t)); !errors.Is(err, ErrNotJoined) {
		t.Errorf("an older certificate: %v, want ErrNotJoined", err)
	}
	clk.now = second.NotAfter.Add(time.Second)
	if _, _, err := s.Renew(t.Context(), []*x509.Certificate{second}, csr(t)); !errors.Is(err, machine.ErrInvalid) {
		t.Errorf("an expired certificate: %v, want machine.ErrInvalid", err)
	}

	// A certificate the broker's CA issued for a machine that never joined,
	// and one from another trust domain's CA.
	clk.now = t0
	ghostID, _ := machine.ID(td, "acme", "ghost")
	ghost, err := s.opts.CA.Issue(csr(t), ghostID, t0, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Renew(t.Context(), []*x509.Certificate{parse(t, ghost)}, csr(t)); !errors.Is(err, ErrNotJoined) {
		t.Errorf("a machine that never joined: %v, want ErrNotJoined", err)
	}
	otherTD := spiffeid.RequireTrustDomainFromString("other.example.test")
	otherID, _ := machine.ID(otherTD, "acme", "builder-1")
	other, err := newCA(t, otherTD).Issue(csr(t), otherID, t0, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Renew(t.Context(), []*x509.Certificate{parse(t, other)}, csr(t)); !errors.Is(err, machine.ErrInvalid) {
		t.Errorf("another trust domain's certificate: %v, want machine.ErrInvalid", err)
	}
}
