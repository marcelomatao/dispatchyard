package server

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/config"
	"github.com/marcelomatao/dispatchyard/internal/identity/agent"
	"github.com/marcelomatao/dispatchyard/internal/identity/oidc"
)

// writeTestCert writes a self-signed certificate for 127.0.0.1 and its key
// to a temp dir and returns the two paths and the certificate.
func writeTestCert(t *testing.T) (certFile, keyFile string, cert *x509.Certificate) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "dispatchyard test"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		IPAddresses:  []net.IP{net.IPv4(127, 0, 0, 1)},
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err = x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	certFile, keyFile = filepath.Join(dir, "tls.crt"), filepath.Join(dir, "tls.key")
	if err := os.WriteFile(certFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}), 0o600); err != nil {
		t.Fatal(err)
	}
	return certFile, keyFile, cert
}

func TestRunClusterRefusesBadConfig(t *testing.T) {
	certFile, keyFile, _ := writeTestCert(t)
	signIn := oidc.Config{
		Issuer: "https://id.example.test", ClientID: "dispatchyard",
		ClientSecret: "test-secret-xyzzy", PublicURL: "https://dy.example.test",
	}
	agents := agent.Config{
		Resource: "https://dy.example.test/mcp", AuthorizationServers: []string{"https://as.example.test"},
		Agents: []config.Agent{{Name: "build-bot", Issuer: "https://as.example.test", ClientID: "build-bot",
			Owner: "ops", Customer: "acme"}},
	}
	tests := []struct {
		name string
		cfg  ClusterConfig
		want string
	}{
		{
			name: "no listen address",
			cfg:  ClusterConfig{TLSCertFile: certFile, TLSKeyFile: keyFile, SignIn: signIn, Agents: agents},
			want: "listen",
		},
		{
			name: "no certificate",
			cfg:  ClusterConfig{Listen: "127.0.0.1:0", TLSKeyFile: keyFile, SignIn: signIn, Agents: agents},
			want: "TLS",
		},
		{
			name: "a key that is not a key",
			cfg: ClusterConfig{Listen: "127.0.0.1:0", TLSCertFile: certFile, TLSKeyFile: certFile,
				SignIn: signIn, Agents: agents},
			want: "TLS",
		},
		{
			name: "no sign-in",
			cfg:  ClusterConfig{Listen: "127.0.0.1:0", TLSCertFile: certFile, TLSKeyFile: keyFile, Agents: agents},
			want: "sign-in",
		},
		{
			name: "no MCP resource for agents",
			cfg:  ClusterConfig{Listen: "127.0.0.1:0", TLSCertFile: certFile, TLSKeyFile: keyFile, SignIn: signIn},
			want: "mcp_resource, agent_auth_servers and agents_file",
		},
		{
			name: "no registered agents",
			cfg: ClusterConfig{Listen: "127.0.0.1:0", TLSCertFile: certFile, TLSKeyFile: keyFile, SignIn: signIn,
				Agents: agent.Config{Resource: agents.Resource, AuthorizationServers: agents.AuthorizationServers}},
			want: "no registered agents",
		},
		{
			name: "an MCP resource at the root, where the board is",
			cfg: ClusterConfig{Listen: "127.0.0.1:0", TLSCertFile: certFile, TLSKeyFile: keyFile, SignIn: signIn,
				Agents: agent.Config{Resource: "https://dy.example.test", AuthorizationServers: agents.AuthorizationServers,
					Agents: agents.Agents}},
			want: "no path",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tc.cfg.Ready = func(string) { t.Error("the server started listening") }
			err := RunCluster(t.Context(), tc.cfg)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("RunCluster() error = %v, want one about %s", err, tc.want)
			}
			if strings.Contains(err.Error(), "xyzzy") {
				t.Errorf("the error shows the client secret: %v", err)
			}
		})
	}
}

// A listener RunCluster is given in place of an address is served on, and
// closed however it returns, even when the config is refused first.
func TestRunClusterClosesTheListenerItIsGiven(t *testing.T) {
	var lc net.ListenConfig
	lis, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	err = RunCluster(t.Context(), ClusterConfig{Listener: lis})
	if err == nil || !strings.Contains(err.Error(), "mcp_resource") {
		t.Fatalf("RunCluster() error = %v, want one about the MCP resource, not about a listen address", err)
	}
	// A listener left open would wait for a connection: a deadline ends it.
	if err := lis.(*net.TCPListener).SetDeadline(time.Now().Add(5 * time.Second)); err != nil &&
		!errors.Is(err, net.ErrClosed) {
		t.Fatal(err)
	}
	if _, err := lis.Accept(); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("the listener after RunCluster returned: Accept() = %v, want it closed", err)
	}
}
