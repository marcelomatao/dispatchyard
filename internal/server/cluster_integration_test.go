//go:build integration

package server

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/coreos/go-oidc/v3/oidc/oidctest"

	"github.com/marcelomatao/dispatchyard/internal/identity/oidc"
	"github.com/marcelomatao/dispatchyard/internal/identity/role"
)

// runningCluster is a cluster-mode server started by startCluster, and a
// client that trusts its certificate and does not follow redirects.
type runningCluster struct {
	base   string
	client *http.Client
	issuer string
	// as issues the agents' tokens for the MCP endpoint at base/mcp.
	as *testAS
	// idpKey signs the provider's ID tokens, as key id "k1".
	idpKey *rsa.PrivateKey
	// roots trusts the server's certificate.
	roots *x509.CertPool
	// stop stops the server and returns what RunCluster did; the test's
	// cleanup calls it too, so it may be called before.
	stop func() error
}

func startCluster(t *testing.T) *runningCluster {
	t.Helper()
	return startClusterWith(t, AgentSessions{})
}

// startClusterWith starts a cluster whose agents' sessions are as given.
func startClusterWith(t *testing.T, sessions AgentSessions) *runningCluster {
	t.Helper()
	return startClusterWithCheckpoints(t, sessions, Checkpoints{})
}

// startClusterWithCheckpoints starts a cluster whose agents' sessions and
// checkpoints are as given.
func startClusterWithCheckpoints(t *testing.T, sessions AgentSessions, checkpoints Checkpoints) *runningCluster {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	idp := &oidctest.Server{PublicKeys: []oidctest.PublicKey{{PublicKey: key.Public(), KeyID: "k1", Algorithm: "RS256"}}}
	provider := httptest.NewTLSServer(idp)
	t.Cleanup(provider.Close)
	idp.SetIssuer(provider.URL)

	certFile, keyFile, cert := writeTestCert(t)
	// The MCP resource names the listener's address, so the listener is
	// opened first, and the broker serves on it.
	lis := heldListener(t)
	listen := lis.Addr().String()
	as := newTestAS(t)
	ctx, cancel := context.WithCancel(t.Context())
	ready := make(chan string, 1)
	result := make(chan error, 1)
	go func() {
		result <- RunCluster(ctx, ClusterConfig{
			Listener: lis, TLSCertFile: certFile, TLSKeyFile: keyFile,
			SignIn: oidc.Config{
				Issuer: provider.URL, ClientID: "dispatchyard", ClientSecret: "test-secret",
				PublicURL: "https://dy.example.test", HTTPClient: provider.Client(),
			},
			Roles:       viewersMapping(t),
			Agents:      as.agentConfig("https://" + listen + "/mcp"),
			Sessions:    sessions,
			Checkpoints: checkpoints,
			Ready:       func(addr string) { ready <- addr },
		})
	}()
	var addr string
	select {
	case addr = <-ready:
	case err := <-result:
		t.Fatalf("RunCluster returned before ready: %v", err)
	}
	stop := sync.OnceValue(func() error {
		cancel()
		return <-result
	})
	t.Cleanup(func() {
		if err := stop(); err != nil {
			t.Errorf("RunCluster: %v", err)
		}
	})
	roots := x509.NewCertPool()
	roots.AddCert(cert)
	client := &http.Client{
		Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}},
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	t.Cleanup(client.CloseIdleConnections)
	return &runningCluster{
		base: "https://" + addr, client: client, issuer: provider.URL, as: as, idpKey: key, roots: roots,
		stop: stop,
	}
}

// answer is what the server answered, its body read and closed.
type answer struct {
	StatusCode int
	Header     http.Header
	TLS        *tls.ConnectionState
}

func (c *runningCluster) get(t *testing.T, path string) answer {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, c.base+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := c.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	return answer{StatusCode: resp.StatusCode, Header: resp.Header, TLS: resp.TLS}
}

// TestIntegrationClusterSendsPeopleToSignIn checks the cluster listener:
// HTTPS only, and the board sends a stranger to the provider by way of
// /auth/login, with a __Host- cookie.
func TestIntegrationClusterSendsPeopleToSignIn(t *testing.T) {
	c := startCluster(t)

	resp := c.get(t, "/board")
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/auth/login?return=%2Fboard" {
		t.Fatalf("GET /board = %d to %q, want 303 to /auth/login", resp.StatusCode, resp.Header.Get("Location"))
	}
	if resp.TLS == nil || resp.TLS.Version != tls.VersionTLS13 {
		t.Errorf("the connection is not TLS 1.3: %+v", resp.TLS)
	}

	resp = c.get(t, "/auth/login?return=%2Fboard")
	loc, err := url.Parse(resp.Header.Get("Location"))
	if resp.StatusCode != http.StatusFound || err != nil || !strings.HasPrefix(loc.String(), c.issuer+"/auth?") {
		t.Fatalf("GET /auth/login = %d to %q, want 302 to the provider", resp.StatusCode, loc)
	}
	if got := loc.Query().Get("redirect_uri"); got != "https://dy.example.test/auth/callback" {
		t.Errorf("redirect_uri = %q, want the public URL's /auth/callback", got)
	}
	set := resp.Header.Get("Set-Cookie")
	for _, attr := range []string{"__Host-dispatchyard_login=", "Path=/", "HttpOnly", "Secure", "SameSite=Lax"} {
		if !strings.Contains(set, attr) {
			t.Errorf("Set-Cookie %q lacks %s", set, attr)
		}
	}
	if strings.Contains(set, "Domain") {
		t.Errorf("Set-Cookie %q has a Domain", set)
	}
}

func TestIntegrationClusterRefusesOldTLS(t *testing.T) {
	c := startCluster(t)
	old := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{
		RootCAs:    c.client.Transport.(*http.Transport).TLSClientConfig.RootCAs,
		MaxVersion: tls.VersionTLS12,
	}}}
	defer old.CloseIdleConnections()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, c.base+"/board", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := old.Do(req)
	if err == nil {
		_ = resp.Body.Close()
		t.Fatal("a TLS 1.2 client was served")
	}
}

func TestIntegrationClusterHasNoPlainHTTP(t *testing.T) {
	c := startCluster(t)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet,
		"http://"+strings.TrimPrefix(c.base, "https://")+"/board", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return // refused outright
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("plain-http GET /board = %d, want it refused", resp.StatusCode)
	}
}

// viewersMapping makes the group dy-viewers viewers, dy-operators operators
// up to level D and dy-admins admins.
func viewersMapping(t *testing.T) role.Mapping {
	t.Helper()
	m, err := role.NewMapping([]role.Grant{
		{Group: "dy-viewers", Roles: []role.Role{role.Viewer}},
		{Group: "globex-people", Roles: []role.Role{role.Viewer, role.Admin}, Customers: []string{"globex"}},
		{Group: "dy-operators", Roles: []role.Role{role.Operator}, MaxLevel: role.LevelD},
		{Group: "dy-admins", Roles: []role.Role{role.Admin}},
	})
	if err != nil {
		t.Fatal(err)
	}
	return m
}
