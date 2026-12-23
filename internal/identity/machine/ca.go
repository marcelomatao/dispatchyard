package machine

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"math/big"
	"net/url"
	"time"

	"github.com/spiffe/go-spiffe/v2/bundle/x509bundle"
	"github.com/spiffe/go-spiffe/v2/spiffeid"
	"github.com/spiffe/go-spiffe/v2/svid/x509svid"
)

// clockSkew is how far before now a certificate starts, so a machine whose
// clock is a little behind can use it at once.
const clockSkew = time.Minute

// CA is the broker's machine certificate authority: it issues machines'
// certificates and checks the ones they present.
type CA struct {
	cert   *x509.Certificate
	key    crypto.Signer
	td     spiffeid.TrustDomain
	bundle *x509bundle.Bundle
}

// NewCA returns the CA of trust domain td from its certificate and private
// key, both PEM. The certificate must be a CA's, allowed to sign
// certificates, and the key must be its own.
func NewCA(td spiffeid.TrustDomain, certPEM, keyPEM []byte) (*CA, error) {
	cb, _ := pem.Decode(certPEM)
	kb, _ := pem.Decode(keyPEM)
	if cb == nil || cb.Type != "CERTIFICATE" || kb == nil || kb.Type != "PRIVATE KEY" {
		return nil, fmt.Errorf("%w: want a CERTIFICATE and a PKCS #8 PRIVATE KEY in PEM", ErrInvalid)
	}
	cert, err := x509.ParseCertificate(cb.Bytes)
	if err != nil {
		return nil, fmt.Errorf("%w: the CA certificate: %w", ErrInvalid, err)
	}
	if !cert.IsCA || cert.KeyUsage&x509.KeyUsageCertSign == 0 {
		return nil, fmt.Errorf("%w: the CA certificate may not sign certificates", ErrInvalid)
	}
	k, err := x509.ParsePKCS8PrivateKey(kb.Bytes)
	if err != nil {
		return nil, fmt.Errorf("%w: the CA key: %w", ErrInvalid, err)
	}
	key, ok := k.(crypto.Signer)
	if !ok || !samePublic(key.Public(), cert.PublicKey) {
		return nil, fmt.Errorf("%w: the CA key is not the CA certificate's", ErrInvalid)
	}
	return &CA{cert: cert, key: key, td: td, bundle: x509bundle.FromX509Authorities(td, []*x509.Certificate{cert})}, nil
}

func samePublic(a, b crypto.PublicKey) bool {
	ka, ok := a.(interface{ Equal(crypto.PublicKey) bool })
	return ok && ka.Equal(b)
}

// GenerateCA makes a new CA for td, valid from now for ttl, with an
// ECDSA P-256 key, and returns its certificate and its key in PEM.
func GenerateCA(td spiffeid.TrustDomain, now time.Time, ttl time.Duration) (certPEM, keyPEM []byte, _ error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, err
	}
	serial, err := newSerial()
	if err != nil {
		return nil, nil, err
	}
	tmpl := &x509.Certificate{
		SerialNumber: serial, Subject: pkix.Name{CommonName: "dispatchyard machine CA " + td.Name()},
		URIs: []*url.URL{td.ID().URL()}, NotBefore: now.Add(-clockSkew), NotAfter: now.Add(ttl),
		KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageCRLSign, BasicConstraintsValid: true, IsCA: true,
		MaxPathLenZero: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, key.Public(), key)
	if err != nil {
		return nil, nil, err
	}
	kd, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, nil, err
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: kd}), nil
}

func newSerial() (*big.Int, error) {
	return rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
}

// TrustDomain returns the CA's trust domain.
func (ca *CA) TrustDomain() spiffeid.TrustDomain { return ca.td }

// Pool returns a pool holding the CA's certificate, for a TLS server's
// ClientCAs and a node agent's check of its own certificate.
func (ca *CA) Pool() *x509.CertPool {
	p := x509.NewCertPool()
	p.AddCert(ca.cert)
	return p
}

// CertPEM returns the CA's certificate in PEM.
func (ca *CA) CertPEM() []byte {
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ca.cert.Raw})
}

// Issue returns a certificate, DER, for the key csr asks for, naming id,
// valid from now for ttl, but no longer than the CA itself. The request
// must be signed by its own key, an ECDSA P-256 or P-384 or an Ed25519
// key; the certificate is for client authentication only.
func (ca *CA) Issue(csr *x509.CertificateRequest, id spiffeid.ID, now time.Time, ttl time.Duration) ([]byte, error) {
	if err := csr.CheckSignature(); err != nil {
		return nil, fmt.Errorf("%w: the request's signature: %w", ErrInvalid, err)
	}
	switch k := csr.PublicKey.(type) {
	case ed25519.PublicKey:
	case *ecdsa.PublicKey:
		if k.Curve != elliptic.P256() && k.Curve != elliptic.P384() {
			return nil, fmt.Errorf("%w: an ECDSA key on another curve than P-256 or P-384", ErrInvalid)
		}
	default:
		return nil, fmt.Errorf("%w: a %T key; want ECDSA P-256 or P-384, or Ed25519", ErrInvalid, csr.PublicKey)
	}
	if _, _, err := Parse(ca.td, id); err != nil {
		return nil, err
	}
	serial, err := newSerial()
	if err != nil {
		return nil, err
	}
	notAfter := now.Add(ttl)
	if notAfter.After(ca.cert.NotAfter) {
		notAfter = ca.cert.NotAfter
	}
	tmpl := &x509.Certificate{
		SerialNumber: serial, URIs: []*url.URL{id.URL()}, NotBefore: now.Add(-clockSkew), NotAfter: notAfter,
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca.cert, csr.PublicKey, ca.key)
	if err != nil {
		return nil, fmt.Errorf("machine: issue a certificate: %w", err)
	}
	return der, nil
}

// Verify checks the certificate chain a machine presented, leaf first, as
// of now, and returns the customer and the name of the machine it names.
func (ca *CA) Verify(chain []*x509.Certificate, now time.Time) (spiffeid.ID, error) {
	id, _, err := x509svid.Verify(chain, ca.bundle, x509svid.WithTime(now))
	if err != nil {
		return spiffeid.ID{}, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	if _, _, err := Parse(ca.td, id); err != nil {
		return spiffeid.ID{}, err
	}
	return id, nil
}

// LoadCA returns the CA from its certificate and private key, both PEM,
// as GenerateCA made them: its trust domain is the one the certificate
// names, as its only URI, spiffe://TRUST-DOMAIN.
func LoadCA(certPEM, keyPEM []byte) (*CA, error) {
	cb, _ := pem.Decode(certPEM)
	if cb == nil || cb.Type != "CERTIFICATE" {
		return nil, fmt.Errorf("%w: want a CERTIFICATE in PEM", ErrInvalid)
	}
	cert, err := x509.ParseCertificate(cb.Bytes)
	if err != nil {
		return nil, fmt.Errorf("%w: the CA certificate: %w", ErrInvalid, err)
	}
	if len(cert.URIs) != 1 {
		return nil, fmt.Errorf("%w: the CA certificate names no trust domain as its one URI", ErrInvalid)
	}
	id, err := spiffeid.FromURI(cert.URIs[0])
	if err != nil || id.Path() != "" {
		return nil, fmt.Errorf("%w: the CA certificate's URI is not spiffe://TRUST-DOMAIN", ErrInvalid)
	}
	return NewCA(id.TrustDomain(), certPEM, keyPEM)
}
