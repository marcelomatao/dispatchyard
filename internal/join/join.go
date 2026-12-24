package join

import (
	"context"
	"crypto/x509"
	"fmt"
	"strings"
	"time"

	"github.com/spiffe/go-spiffe/v2/spiffeid"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/identity/machine"
)

// customerOf reads the customer from a code's form, prefix.customer.secret.
func customerOf(code string) (eventlog.CustomerID, bool) {
	parts := strings.Split(code, ".")
	if len(parts) != 3 || parts[0] != codePrefix || parts[1] == "" || len(parts[2]) != 32 {
		return "", false
	}
	return eventlog.CustomerID(parts[1]), true
}

// Join trades a code, once and before it expires, for a certificate for
// the key csr asks for, naming the code's machine, and returns it with the
// machine's SPIFFE ID.
func (s *Service) Join(ctx context.Context, code string, csr *x509.CertificateRequest) ([]byte, spiffeid.ID, error) {
	c, ok := customerOf(code)
	if !ok {
		return nil, spiffeid.ID{}, ErrBadCode
	}
	var der []byte
	var id spiffeid.ID
	err := s.append(ctx, c, func(v *View) ([]eventlog.Event, error) {
		now := s.opts.Clock()
		k, ok := v.Code(hash(code))
		if !ok || k.Used || !now.Before(k.ExpiresAt) {
			return nil, ErrBadCode
		}
		var err error
		if id, err = machine.ID(s.opts.CA.TrustDomain(), c, k.Machine); err != nil {
			return nil, err
		}
		cert, err := s.issue(csr, id, now)
		if err != nil {
			return nil, err
		}
		der = cert.Raw
		return []eventlog.Event{newEvent(c, brokerActor, TypeJoined, k.Machine, now, certData{
			CodeHash: hash(code), Machine: k.Machine, Serial: cert.SerialNumber.Text(16), NotAfter: cert.NotAfter.UTC(),
		})}, nil
	})
	if err != nil {
		return nil, spiffeid.ID{}, err
	}
	return der, id, nil
}

// JoinNode trades token, the service account token of a Kubernetes node's
// agent, for a certificate for the key csr asks for, naming the machine as
// the node, in the customer its cluster is listed for. A node may join
// again, as when it was down longer than its certificate lasted, but never
// as a machine that joined with a code or from another cluster.
func (s *Service) JoinNode(ctx context.Context, token string, csr *x509.CertificateRequest) ([]byte, spiffeid.ID, error) {
	if s.opts.Nodes == nil {
		return nil, spiffeid.ID{}, fmt.Errorf("%w: no cluster is listed", ErrBadToken)
	}
	n, err := s.opts.Nodes.Verify(token)
	if err != nil {
		return nil, spiffeid.ID{}, fmt.Errorf("%w: %w", ErrBadToken, err)
	}
	id, err := machine.ID(s.opts.CA.TrustDomain(), n.Customer, n.Name)
	if err != nil {
		return nil, spiffeid.ID{}, err
	}
	var der []byte
	err = s.append(ctx, n.Customer, func(v *View) ([]eventlog.Event, error) {
		if m, ok := v.Machine(n.Name); ok && m.Cluster != n.Cluster {
			return nil, ErrNameTaken
		}
		now := s.opts.Clock()
		cert, err := s.issue(csr, id, now)
		if err != nil {
			return nil, err
		}
		der = cert.Raw
		return []eventlog.Event{newEvent(n.Customer, brokerActor, TypeNodeJoined, n.Name, now, nodeData{
			Cluster: n.Cluster, PodUID: n.PodUID, Machine: n.Name,
			Serial: cert.SerialNumber.Text(16), NotAfter: cert.NotAfter.UTC(),
		})}, nil
	})
	if err != nil {
		return nil, spiffeid.ID{}, err
	}
	return der, id, nil
}

func (s *Service) issue(csr *x509.CertificateRequest, id spiffeid.ID, now time.Time) (*x509.Certificate, error) {
	der, err := s.opts.CA.Issue(csr, id, now, s.opts.CertTTL)
	if err != nil {
		return nil, err
	}
	return x509.ParseCertificate(der)
}
