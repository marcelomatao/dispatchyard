package join

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"
)

// Identity is a machine's key and certificate, with the CA that issued
// it.
type Identity struct {
	Key      *ecdsa.PrivateKey
	Cert     *x509.Certificate
	CA       *x509.Certificate
	SPIFFEID string
}

// TLS returns id as a client certificate.
func (id *Identity) TLS() tls.Certificate {
	return tls.Certificate{Certificate: [][]byte{id.Cert.Raw}, PrivateKey: id.Key, Leaf: id.Cert}
}

// Client is a node agent's side of joining: it trades a code, and then
// its certificate, for a certificate for a new key of its own.
type Client struct {
	// Broker is the broker's machines' address, https://host:port.
	Broker *url.URL
	// Roots checks the broker's TLS certificate; nil means the system's.
	Roots *x509.CertPool
}

// Join trades code for the machine's first identity.
func (c *Client) Join(ctx context.Context, code string) (*Identity, error) {
	return c.trade(ctx, JoinPath, nil, func(csr string) any { return Request{Code: code, CSR: csr} })
}

// JoinNode trades token, a Kubernetes node's agent's service account token,
// for the node's identity.
func (c *Client) JoinNode(ctx context.Context, token string) (*Identity, error) {
	return c.trade(ctx, JoinNodePath, nil, func(csr string) any { return NodeRequest{Token: token, CSR: csr} })
}

// Renew trades id, while it is valid, for the machine's next identity.
func (c *Client) Renew(ctx context.Context, id *Identity) (*Identity, error) {
	return c.trade(ctx, RenewPath, id, func(csr string) any { return RenewRequest{CSR: csr} })
}

func (c *Client) trade(ctx context.Context, path string, current *Identity, body func(csr string) any) (*Identity, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	der, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{}, key)
	if err != nil {
		return nil, err
	}
	b, err := json.Marshal(body(string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: der}))))
	if err != nil {
		return nil, err
	}
	cfg := &tls.Config{MinVersion: tls.VersionTLS13, RootCAs: c.Roots}
	if current != nil {
		cfg.Certificates = []tls.Certificate{current.TLS()}
	}
	hc := &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{TLSClientConfig: cfg}}
	defer hc.CloseIdleConnections()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.Broker.ResolveReference(&url.URL{Path: path}).String(), bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("join: reach the broker: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		return nil, fmt.Errorf("join: read the broker's answer: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		var e struct{ Error string }
		_ = json.Unmarshal(raw, &e)
		return nil, &RefusedError{Status: resp.StatusCode, Message: e.Error}
	}
	var out Certificate
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("join: the broker's answer: %w", err)
	}
	cert, err := parsePEMCert(out.Certificate)
	if err != nil {
		return nil, err
	}
	ca, err := parsePEMCert(out.CA)
	if err != nil {
		return nil, err
	}
	if pub, ok := cert.PublicKey.(*ecdsa.PublicKey); !ok || !pub.Equal(&key.PublicKey) {
		return nil, errors.New("join: the broker's certificate is for another key")
	}
	return &Identity{Key: key, Cert: cert, CA: ca, SPIFFEID: out.SPIFFEID}, nil
}

// RefusedError is the broker's refusal of a join or a renewal.
type RefusedError struct {
	Status  int
	Message string
}

func (e *RefusedError) Error() string {
	return fmt.Sprintf("join: the broker refused (%d): %s", e.Status, e.Message)
}

func parsePEMCert(s string) (*x509.Certificate, error) {
	b, _ := pem.Decode([]byte(s))
	if b == nil || b.Type != "CERTIFICATE" {
		return nil, errors.New("join: the broker's answer holds no PEM certificate")
	}
	return x509.ParseCertificate(b.Bytes)
}
