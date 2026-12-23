package join

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"errors"
	"strings"
	"testing"
)

// csr is a request for a new key of the node agent's own.
func csr(t *testing.T) *x509.CertificateRequest {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{}, key)
	if err != nil {
		t.Fatal(err)
	}
	r, err := x509.ParseCertificateRequest(der)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func parse(t *testing.T, der []byte) *x509.Certificate {
	t.Helper()
	c, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// A code joins its machine once, before it expires; the certificate names
// the machine, and the code is never kept, only its hash.
func TestJoin(t *testing.T) {
	s, clk := newService(t)
	code, expires, err := s.MakeCode(t.Context(), "acme", "user:ana", "builder-1")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(code, "dyj1.acme.") || !expires.Equal(t0.Add(DefaultCodeTTL)) {
		t.Errorf("code %q, expires %v", code, expires)
	}
	der, id, err := s.Join(t.Context(), code, csr(t))
	if err != nil {
		t.Fatal(err)
	}
	if id.String() != "spiffe://dy.example.test/customer/acme/machine/builder-1" || parse(t, der).URIs[0].String() != id.String() {
		t.Errorf("joined as %s", id)
	}
	if _, _, err := s.Join(t.Context(), code, csr(t)); !errors.Is(err, ErrBadCode) {
		t.Errorf("a reused code: %v, want ErrBadCode", err)
	}
	expired, _, err := s.MakeCode(t.Context(), "acme", "user:ana", "builder-2")
	if err != nil {
		t.Fatal(err)
	}
	clk.now = clk.now.Add(DefaultCodeTTL)
	if _, _, err := s.Join(t.Context(), expired, csr(t)); !errors.Is(err, ErrBadCode) {
		t.Errorf("an expired code: %v, want ErrBadCode", err)
	}
	for _, bad := range []string{"", "dyj1.acme.short", "dyj1.globex." + strings.Repeat("a", 32), code + "x"} {
		if _, _, err := s.Join(t.Context(), bad, csr(t)); !errors.Is(err, ErrBadCode) {
			t.Errorf("code %q: %v, want ErrBadCode", bad, err)
		}
	}
	if _, _, err := s.MakeCode(t.Context(), "acme", "user:ana", "has space"); !errors.Is(err, ErrInvalid) {
		t.Errorf("a bad machine name: %v, want ErrInvalid", err)
	}
}

// The view survives a snapshot, so a restart does not forget which codes
// were used.
func TestViewSnapshot(t *testing.T) {
	s, _ := newService(t)
	code, _, err := s.MakeCode(t.Context(), "acme", "user:ana", "builder-1")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Join(t.Context(), code, csr(t)); err != nil {
		t.Fatal(err)
	}
	var b []byte
	var snapErr error
	if err := s.Read(t.Context(), "acme", func(v *View) { b, snapErr = v.Snapshot() }); err != nil || snapErr != nil {
		t.Fatal(err, snapErr)
	}
	v := NewView()
	if err := v.Restore(b); err != nil {
		t.Fatal(err)
	}
	if c, ok := v.Code(hash(code)); !ok || !c.Used {
		t.Errorf("the restored view lost the used code: %+v, %v", c, ok)
	}
	if m, ok := v.Machine("builder-1"); !ok || m.Serial == "" {
		t.Errorf("the restored view lost the machine: %+v, %v", m, ok)
	}
}
