package join

import (
	"context"
	"crypto/x509"

	"github.com/spiffe/go-spiffe/v2/spiffeid"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/identity/machine"
)

// Renew trades a machine's latest certificate, while it is still valid,
// for a new one for the key csr asks for, and returns it with the
// machine's SPIFFE ID. chain is the certificate chain the machine
// presented over mutual TLS, leaf first.
func (s *Service) Renew(ctx context.Context, chain []*x509.Certificate, csr *x509.CertificateRequest) ([]byte, spiffeid.ID, error) {
	now := s.opts.Clock()
	id, err := s.opts.CA.Verify(chain, now)
	if err != nil {
		return nil, spiffeid.ID{}, err
	}
	c, name, err := machine.Parse(s.opts.CA.TrustDomain(), id)
	if err != nil {
		return nil, spiffeid.ID{}, err
	}
	var der []byte
	err = s.append(ctx, c, func(v *View) ([]eventlog.Event, error) {
		m, ok := v.Machine(name)
		if !ok || m.Serial != chain[0].SerialNumber.Text(16) {
			return nil, ErrNotJoined
		}
		cert, err := s.issue(csr, id, now)
		if err != nil {
			return nil, err
		}
		der = cert.Raw
		return []eventlog.Event{newEvent(c, "machine:"+name, TypeRenewed, name, now, certData{
			Machine: name, Serial: cert.SerialNumber.Text(16), NotAfter: cert.NotAfter.UTC(),
		})}, nil
	})
	if err != nil {
		return nil, spiffeid.ID{}, err
	}
	return der, id, nil
}
