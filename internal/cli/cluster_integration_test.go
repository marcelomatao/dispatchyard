//go:build integration

package cli

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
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
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coreos/go-oidc/v3/oidc/oidctest"
	jose "github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/marcelomatao/dispatchyard/internal/agentsession"
	"github.com/marcelomatao/dispatchyard/internal/blocker"
	"github.com/marcelomatao/dispatchyard/internal/blocker/answer"
	"github.com/marcelomatao/dispatchyard/internal/config"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/identity/agent"
	"github.com/marcelomatao/dispatchyard/internal/identity/oidc"
	"github.com/marcelomatao/dispatchyard/internal/sealing"
	"github.com/marcelomatao/dispatchyard/internal/server"
	"github.com/marcelomatao/dispatchyard/internal/store/postgres"
)

// A cluster broker whose sessions are opened from its settings keeps
// agents' sessions and blockers in Postgres, each in its agent's customer,
// sealed with keys from its master key file and keys folder; another
// customer's agent can neither see them nor use them.
func TestIntegrationClusterKeepsAgentsInPostgres(t *testing.T) {
	schema, app, ownerDSN, appDSN := emptySchema(t)
	if code, out := migrate(t, schema, app, ownerDSN); code != 0 {
		t.Fatalf("migrate: exit %d:\n%s", code, out)
	}
	dir := t.TempDir()
	if _, err := sealing.GenerateMasterKey(filepath.Join(dir, "master.key")); err != nil {
		t.Fatal(err)
	}
	answerKey, err := answer.GenerateKeyFile(filepath.Join(dir, "answer.key"))
	if err != nil {
		t.Fatal(err)
	}
	s := config.Settings{
		Mode: config.ModeCluster, PostgresDSN: appDSN, PostgresSchema: schema,
		MasterKeyFile: filepath.Join(dir, "master.key"), KeysDir: filepath.Join(dir, "keys"),
		AnswerKeyFile: filepath.Join(dir, "answer.key"),
	}
	sessions, people, closeSessions, err := openClusterSessions(t.Context(), s, nil)
	if err != nil {
		t.Fatal(err)
	}
	// People's sessions are kept in the same schema, where every broker
	// of the cluster reads them.
	if _, ok := people.(*postgres.SessionStore); !ok {
		t.Errorf("people's sessions are kept in %T, want Postgres", people)
	}
	if sessions.Signer == nil || sessions.Signer.KeyID() != answerKey.KeyID() {
		t.Errorf("the sessions sign answers with %v, want the key in answer_key_file, %s",
			sessions.Signer, answerKey.KeyID())
	}
	b := startTestCluster(t, sessions)
	closeAfter(t, b, closeSessions)

	acme, globex := b.connect(t, "build-bot"), b.connect(t, "globex-bot")
	session := callTool(t, acme, "register", map[string]any{})["session_id"].(string)
	raised := callTool(t, acme, "raise_blocker", map[string]any{
		"session_id": session, "question": "Ship the release?", "holds_up": "the release", "level": "D",
	})["blocker_id"].(string)
	globexSession := callTool(t, globex, "register", map[string]any{})["session_id"].(string)
	for _, tool := range []string{"heartbeat", "raise_blocker"} {
		res, err := globex.CallTool(t.Context(), &mcp.CallToolParams{Name: tool, Arguments: map[string]any{
			"session_id": session, "question": "Whose session?", "holds_up": "nothing", "level": "D",
		}})
		if err == nil && !res.IsError {
			t.Errorf("globex-bot's %s on acme's session succeeded: %+v", tool, res.StructuredContent)
		}
	}
	for _, d := range subscribeAll(t, globex) {
		if strings.Contains(d, session) || strings.Contains(d, raised) || strings.Contains(d, "acme") {
			t.Errorf("globex-bot was sent acme's event: %s", d)
		}
	}

	// The log, read as the app role: acme has the session and the blocker,
	// sealed with keys a new keyring opens from the same files; globex has
	// its own session only.
	log := openAppLog(t, appDSN, schema)
	events, err := log.Read(t.Context(), "acme", 1, 10)
	if err != nil || len(events) != 2 {
		t.Fatalf("acme's log: %d events, %v; want the session and the blocker", len(events), err)
	}
	if e := events[0]; e.Type != agentsession.TypeRegistered || e.Subject != session || e.Actor != "agent:build-bot" {
		t.Errorf("acme's event 1: %s of %s by %s, want build-bot's session %s", e.Type, e.Subject, e.Actor, session)
	}
	if e := events[1]; e.Type != blocker.RaisedType || e.Subject != raised {
		t.Errorf("acme's event 2: %s of %s, want the blocker %s", e.Type, e.Subject, raised)
	}
	keys, err := openClusterKeys(s)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := blocker.Open(t.Context(), keys, "acme", events[1]); err != nil || got.Question != "Ship the release?" {
		t.Errorf("acme's blocker opened as %+v, %v", got, err)
	}
	if strings.Contains(string(events[1].Data), "Ship the release?") {
		t.Errorf("the blocker's question is in the log unsealed: %s", events[1].Data)
	}
	theirs, err := log.Read(t.Context(), "globex", 1, 10)
	if err != nil || len(theirs) != 1 || theirs[0].Subject != globexSession {
		t.Errorf("globex's log: %d events, %v; want its own session only", len(theirs), err)
	}
}

// The broker refuses to open its log as the role that owns the tables, and
// does not start without its master key, which it never makes.
func TestIntegrationClusterSessionsRefuse(t *testing.T) {
	schema, app, ownerDSN, appDSN := emptySchema(t)
	if code, out := migrate(t, schema, app, ownerDSN); code != 0 {
		t.Fatalf("migrate: exit %d:\n%s", code, out)
	}
	dir := t.TempDir()
	if _, err := sealing.GenerateMasterKey(filepath.Join(dir, "master.key")); err != nil {
		t.Fatal(err)
	}
	if _, err := answer.GenerateKeyFile(filepath.Join(dir, "answer.key")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "open-answer.key"), bytes.Repeat([]byte{7}, 32), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(dir, "open-answer.key"), 0o644); err != nil {
		t.Fatal(err)
	}
	good := config.Settings{
		Mode: config.ModeCluster, PostgresDSN: appDSN, PostgresSchema: schema,
		MasterKeyFile: filepath.Join(dir, "master.key"), KeysDir: filepath.Join(dir, "keys"),
		AnswerKeyFile: filepath.Join(dir, "answer.key"),
	}
	for name, tc := range map[string]struct {
		change func(*config.Settings)
		want   string
	}{
		"the owner's DSN":     {func(s *config.Settings) { s.PostgresDSN = ownerDSN }, "app role"},
		"no master key":       {func(s *config.Settings) { s.MasterKeyFile = filepath.Join(dir, "missing.key") }, "missing.key"},
		"a schema not set up": {func(s *config.Settings) { s.PostgresSchema = schema + "_none" }, "schema"},
		"no answer key": {func(s *config.Settings) { s.AnswerKeyFile = filepath.Join(dir, "missing-answer.key") },
			"missing-answer.key"},
		"an answer key others may read": {func(s *config.Settings) {
			s.AnswerKeyFile = filepath.Join(dir, "open-answer.key")
		}, "chmod 600"},
	} {
		t.Run(name, func(t *testing.T) {
			s := good
			tc.change(&s)
			_, _, closeSessions, err := openClusterSessions(t.Context(), s, nil)
			if err == nil {
				closeSessions()
				t.Fatal("openClusterSessions() = nil error")
			}
			if !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), ":test@") {
				t.Errorf("error %q does not name %s, or shows the DSN", err, tc.want)
			}
		})
	}
	if _, err := os.Stat(filepath.Join(dir, "missing.key")); !os.IsNotExist(err) {
		t.Errorf("a missing master key was made: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "missing-answer.key")); !os.IsNotExist(err) {
		t.Errorf("a missing answer key was made: %v", err)
	}
}

// testCluster is a cluster-mode server on loopback with two registered
// agents of two customers, build-bot of acme and globex-bot of globex.
type testCluster struct {
	resource string
	client   *http.Client
	as       *jose.JSONWebKey
	issuer   string
	// cert is the cluster's TLS certificate.
	cert *x509.Certificate
	stop func()
}

func startTestCluster(t *testing.T, sessions server.AgentSessions) *testCluster {
	t.Helper()
	return startTestClusterWith(t, sessions, server.Checkpoints{})
}

// startTestClusterWith starts a cluster with these sessions and checkpoints.
// Its stop may be called more than once.
func startTestClusterWith(t *testing.T, sessions server.AgentSessions, checkpoints server.Checkpoints,
	opts ...func(*server.ClusterConfig),
) *testCluster {
	t.Helper()
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	idp := &oidctest.Server{PublicKeys: []oidctest.PublicKey{{PublicKey: rsaKey.Public(), KeyID: "k1", Algorithm: "RS256"}}}
	provider := httptest.NewTLSServer(idp)
	t.Cleanup(provider.Close)
	idp.SetIssuer(provider.URL)

	asKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	jwk := &jose.JSONWebKey{Key: asKey, KeyID: "as-key-1", Algorithm: string(jose.ES256), Use: "sig"}
	mux := http.NewServeMux()
	as := httptest.NewTLSServer(mux)
	t.Cleanup(as.Close)
	mux.HandleFunc("GET /.well-known/oauth-authorization-server", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"issuer": as.URL, "jwks_uri": as.URL + "/jwks"})
	})
	mux.HandleFunc("GET /jwks", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{jwk.Public()}})
	})

	certFile, keyFile, cert := writeCert(t)
	listen := freeLoopback(t)
	resource := "https://" + listen + "/mcp"
	ctx, cancel := context.WithCancel(context.WithoutCancel(t.Context()))
	ready, result := make(chan string, 1), make(chan error, 1)
	cfg := server.ClusterConfig{
		Listen: listen, TLSCertFile: certFile, TLSKeyFile: keyFile,
		SignIn: oidc.Config{
			Issuer: provider.URL, ClientID: "dispatchyard", ClientSecret: "test-secret",
			PublicURL: "https://dy.example.test", HTTPClient: provider.Client(),
		},
		Agents: agent.Config{
			Resource: resource, AuthorizationServers: []string{as.URL}, HTTPClient: as.Client(),
			Agents: []config.Agent{
				{Name: "build-bot", Issuer: as.URL, ClientID: "build-bot", Owner: "ops", Customer: "acme"},
				{Name: "globex-bot", Issuer: as.URL, ClientID: "globex-bot", Owner: "ops", Customer: "globex"},
			},
		},
		Sessions: sessions, Checkpoints: checkpoints, Version: "test",
		Ready: func(addr string) { ready <- addr },
	}
	for _, o := range opts {
		o(&cfg)
	}
	go func() { result <- server.RunCluster(ctx, cfg) }()
	select {
	case <-ready:
	case err := <-result:
		cancel()
		t.Fatalf("RunCluster returned before ready: %v", err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(cert)
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS13}}}
	return &testCluster{resource: resource, client: client, as: jwk, issuer: as.URL, cert: cert, stop: sync.OnceFunc(func() {
		cancel()
		if err := <-result; err != nil {
			t.Errorf("RunCluster: %v", err)
		}
		client.CloseIdleConnections()
	})}
}

// closeAfter stops the cluster, then runs closeSessions, when the test
// ends: the server stops using the log before it is closed.
func closeAfter(t *testing.T, c *testCluster, closeSessions func()) {
	t.Cleanup(func() {
		c.stop()
		closeSessions()
	})
}

// testAgent is an agent's MCP session with the cluster, and the messages
// of the progress notifications it was sent.
type testAgent struct {
	cs       *mcp.ClientSession
	progress chan string
}

// token returns an access token of the registered agent client for the
// cluster's resource.
func (c *testCluster) token(t *testing.T, client string) string {
	t.Helper()
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.ES256, Key: c.as},
		(&jose.SignerOptions{}).WithType("at+jwt"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	token, err := jwt.Signed(signer).Claims(map[string]any{
		"iss": c.issuer, "sub": client, "client_id": client, "aud": c.resource,
		"scope": agent.ScopeAgent, "iat": now.Unix(), "exp": now.Add(5 * time.Minute).Unix(), "jti": rand.Text(),
	}).Serialize()
	if err != nil {
		t.Fatal(err)
	}
	return token
}

// connect connects the registered agent client with a token of its own.
func (c *testCluster) connect(t *testing.T, client string) *testAgent {
	t.Helper()
	return connectAgent(t, c.resource, c.token(t, client), c.client.Transport)
}

// connectAgent connects to the MCP resource with token, over next.
func connectAgent(t *testing.T, resource, token string, next http.RoundTripper) *testAgent {
	t.Helper()
	var err error
	a := &testAgent{progress: make(chan string, 100)}
	hc := &http.Client{Transport: bearerToken{token, next}}
	a.cs, err = mcp.NewClient(&mcp.Implementation{Name: "test-agent", Version: "test"}, &mcp.ClientOptions{
		ProgressNotificationHandler: func(_ context.Context, req *mcp.ProgressNotificationClientRequest) {
			a.progress <- req.Params.Message
		},
	}).Connect(t.Context(), &mcp.StreamableClientTransport{Endpoint: resource, HTTPClient: hc}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.cs.Close() })
	return a
}

// CallTool calls a tool as the agent.
func (a *testAgent) CallTool(ctx context.Context, p *mcp.CallToolParams) (*mcp.CallToolResult, error) {
	return a.cs.CallTool(ctx, p)
}

// callTool calls tool with args and returns its structured result.
func callTool(t *testing.T, a *testAgent, tool string, args map[string]any) map[string]any {
	t.Helper()
	res, err := a.CallTool(t.Context(), &mcp.CallToolParams{Name: tool, Arguments: args})
	if err != nil || res.IsError {
		t.Fatalf("%s = (%+v, %v)", tool, res, err)
	}
	b, err := json.Marshal(res.StructuredContent)
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// subscribeAll subscribes the agent to its customer's agent and blocker
// events from the start, and returns the messages it was sent up to the
// position the call returned.
func subscribeAll(t *testing.T, a *testAgent) []string {
	t.Helper()
	res, err := a.CallTool(t.Context(), &mcp.CallToolParams{
		Meta: mcp.Meta{"progressToken": "all", "dev.dispatchyard/after": 0},
		Name: "subscribe", Arguments: map[string]any{"kinds": []string{"agent", "blocker"}},
	})
	if err != nil || res.IsError {
		t.Fatalf("subscribe = (%+v, %v)", res, err)
	}
	pos, ok := res.Meta["dev.dispatchyard/position"].(float64)
	if !ok || pos < 1 {
		t.Fatalf("subscribe returned position %v, want the agent's own session at least", res.Meta)
	}
	var got []string
	for {
		var msg string
		select {
		case msg = <-a.progress:
		case <-t.Context().Done():
			t.Fatalf("got %v, and no notification up to position %v", got, pos)
		}
		got = append(got, msg)
		var d struct {
			Position float64 `json:"position"`
		}
		if err := json.Unmarshal([]byte(msg), &d); err != nil {
			t.Fatalf("message %q: %v", msg, err)
		}
		if d.Position >= pos {
			return got
		}
	}
}

// openAppLog opens the store in schema as the app role, closed when the
// test ends.
func openAppLog(t *testing.T, appDSN, schema string) eventlog.Store {
	t.Helper()
	pool, err := pgxpool.New(t.Context(), appDSN)
	if err != nil {
		t.Fatal(err)
	}
	store, err := postgres.New(t.Context(), pool, schema)
	if err != nil {
		pool.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		store.Close()
		pool.Close()
	})
	return store
}

// bearerToken adds an Authorization header to every request.
type bearerToken struct {
	token string
	next  http.RoundTripper
}

func (b bearerToken) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.token)
	return b.next.RoundTrip(r)
}

// writeCert writes a self-signed certificate for 127.0.0.1 and its key,
// and returns their files and the certificate.
func writeCert(t *testing.T) (certFile, keyFile string, cert *x509.Certificate) {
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
	if cert, err = x509.ParseCertificate(der); err != nil {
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

// freeLoopback returns a loopback address whose port was free a moment ago.
func freeLoopback(t *testing.T) string {
	t.Helper()
	var lc net.ListenConfig
	l, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	return addr
}
