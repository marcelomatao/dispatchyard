package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
	"golang.org/x/oauth2"

	"github.com/marcelomatao/dispatchyard/internal/identity/agent"
)

// clientID is the brokers' at the sign-in provider.
const clientID = "dispatchyard"

// authority issues the run's certificates. They last a week, longer than
// any run.
type authority struct {
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
	pool *x509.CertPool
	file string
}

func newAuthority(dir string) (*authority, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "dispatchyard load test CA"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(7 * 24 * time.Hour), IsCA: true,
		BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return nil, err
	}
	a := &authority{key: key, pool: x509.NewCertPool(), file: filepath.Join(dir, "ca.crt")}
	if a.cert, err = x509.ParseCertificate(der); err != nil {
		return nil, err
	}
	a.pool.AddCert(a.cert)
	return a, writePEM(a.file, "CERTIFICATE", der)
}

func (a *authority) trust() *tls.Config {
	return &tls.Config{RootCAs: a.pool, ServerName: "localhost", MinVersion: tls.VersionTLS13}
}

// issue writes a server certificate for host and 127.0.0.1, and its key.
func (a *authority) issue(dir, name, host string) (certFile, keyFile string, err error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return "", "", err
	}
	serial, err := rand.Int(rand.Reader, big.NewInt(1<<62))
	if err != nil {
		return "", "", err
	}
	tmpl := &x509.Certificate{SerialNumber: serial, Subject: pkix.Name{CommonName: name}, NotBefore: a.cert.NotBefore, NotAfter: a.cert.NotAfter,
		DNSNames: []string{host}, IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)}, KeyUsage: x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, a.cert, &key.PublicKey, a.key)
	if err != nil {
		return "", "", err
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return "", "", err
	}
	certFile, keyFile = filepath.Join(dir, name+".crt"), filepath.Join(dir, name+".key")
	if err := writePEM(certFile, "CERTIFICATE", der); err != nil {
		return "", "", err
	}
	return certFile, keyFile, writePEM(keyFile, "PRIVATE KEY", keyDER)
}

func writePEM(path, typ string, der []byte) error {
	return os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: typ, Bytes: der}), 0o600)
}

// provider is both the people's sign-in provider and the agents'
// authorization server: its metadata, its keys and the tokens it signs. As
// the credentials of gRPC calls, it signs a person in.
type provider struct {
	url    string
	signer jose.Signer
	person jose.Signer
	close  func()
}

func startProvider(ca *authority) (*provider, error) {
	dir, err := os.MkdirTemp("", "dyidp")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	certFile, keyFile, err := ca.issue(dir, "idp", "localhost")
	if err != nil {
		return nil, err
	}
	cert, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		return nil, err
	}
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	key := jose.JSONWebKey{Key: k, KeyID: "load-1", Algorithm: string(jose.ES256), Use: "sig"}
	p := &provider{}
	signing := jose.SigningKey{Algorithm: jose.ES256, Key: key}
	if p.signer, err = jose.NewSigner(signing, (&jose.SignerOptions{}).WithType("at+jwt")); err != nil {
		return nil, err
	}
	if p.person, err = jose.NewSigner(signing, (&jose.SignerOptions{}).WithType("JWT")); err != nil {
		return nil, err
	}
	answer := func(v func() any) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(v())
		}
	}
	metadata := answer(func() any {
		return map[string]any{"issuer": p.url, "jwks_uri": p.url + "/jwks", "authorization_endpoint": p.url + "/auth", "token_endpoint": p.url + "/token",
			"response_types_supported": []string{"code"}, "subject_types_supported": []string{"public"}, "id_token_signing_alg_values_supported": []string{"ES256"},
			"code_challenge_methods_supported": []string{"S256"}}
	})
	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/openid-configuration", metadata)
	mux.HandleFunc("GET /.well-known/oauth-authorization-server", metadata)
	mux.HandleFunc("GET /jwks", answer(func() any { return jose.JSONWebKeySet{Keys: []jose.JSONWebKey{key.Public()}} }))
	srv := httptest.NewUnstartedServer(mux)
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}
	srv.StartTLS()
	p.url, p.close = srv.URL, srv.Close
	return p, nil
}

const tokenLasts = 5 * time.Minute

// agent gives name's access tokens, a new one shortly before each expires.
func (p *provider) agent(name string) oauth2.TokenSource {
	return oauth2.ReuseTokenSource(nil, tokenFunc(func() (*oauth2.Token, error) {
		now := time.Now()
		raw, err := jwt.Signed(p.signer).Claims(map[string]any{"iss": p.url, "sub": name, "client_id": name, "aud": publicURL + "/mcp",
			"scope": agent.ScopeAgent, "iat": now.Unix(), "exp": now.Add(tokenLasts).Unix(), "jti": rand.Text()}).Serialize()
		return &oauth2.Token{AccessToken: raw, TokenType: "Bearer", Expiry: now.Add(tokenLasts - 30*time.Second)}, err
	}))
}

type tokenFunc func() (*oauth2.Token, error)

func (f tokenFunc) Token() (*oauth2.Token, error) { return f() }

// GetRequestMetadata signs a person in for one call.
func (p *provider) GetRequestMetadata(context.Context, ...string) (map[string]string, error) {
	now := time.Now()
	raw, err := jwt.Signed(p.person).Claims(map[string]any{"iss": p.url, "sub": "ana", "aud": clientID, "email": "ana@load.test", "email_verified": true,
		"groups": []string{"people"}, "iat": now.Unix(), "auth_time": now.Unix(), "exp": now.Add(tokenLasts).Unix()}).Serialize()
	return map[string]string{"authorization": "Bearer " + raw}, err
}

// RequireTransportSecurity keeps the tokens off a connection in clear.
func (p *provider) RequireTransportSecurity() bool { return true }
