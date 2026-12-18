//go:build integration

package mcptransport

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	jose "github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/marcelomatao/dispatchyard/internal/config"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/identity/agent"
	"github.com/marcelomatao/dispatchyard/internal/store/postgres"
	"github.com/marcelomatao/dispatchyard/internal/store/sqlite"
)

// subscribeAS is an OAuth authorization server for agents on a loopback
// TLS listener: its metadata, its signing key, and tokens it signs.
type subscribeAS struct {
	srv *httptest.Server
	key jose.JSONWebKey
}

func newSubscribeAS(t *testing.T) *subscribeAS {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	as := &subscribeAS{key: jose.JSONWebKey{Key: k, KeyID: "as-key-1", Algorithm: string(jose.ES256), Use: "sig"}}
	mux := http.NewServeMux()
	as.srv = httptest.NewTLSServer(mux)
	t.Cleanup(as.srv.Close)
	writeJSON := func(w http.ResponseWriter, v any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(v)
	}
	mux.HandleFunc("GET /.well-known/oauth-authorization-server", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, map[string]any{"issuer": as.srv.URL, "jwks_uri": as.srv.URL + "/jwks"})
	})
	mux.HandleFunc("GET /jwks", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, jose.JSONWebKeySet{Keys: []jose.JSONWebKey{as.key.Public()}})
	})
	return as
}

// token returns an access token for client, issued for resource.
func (as *subscribeAS) token(t *testing.T, client, resource string) string {
	t.Helper()
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.ES256, Key: as.key},
		(&jose.SignerOptions{}).WithType("at+jwt"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	raw, err := jwt.Signed(signer).Claims(map[string]any{
		"iss": as.srv.URL, "sub": client, "client_id": client, "aud": resource,
		"scope": agent.ScopeAgent, "iat": now.Unix(), "exp": now.Add(5 * time.Minute).Unix(),
		"jti": rand.Text(),
	}).Serialize()
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// withBearer adds an Authorization header to every request.
type withBearer struct {
	token string
	next  http.RoundTripper
}

func (b withBearer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.token)
	return b.next.RoundTrip(r)
}

// clusterBroker is the broker's MCP endpoint over HTTPS on a loopback
// listener, with two registered agents in two customers: build-bot of
// acme and globex-bot of globex.
type clusterBroker struct {
	resource string
	as       *subscribeAS
	srv      *httptest.Server
}

func startClusterBroker(t *testing.T, store eventlog.Store) *clusterBroker {
	t.Helper()
	s, err := NewServer(ServerOptions{Version: "test", Log: store, SubscribeWait: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	b := &clusterBroker{as: newSubscribeAS(t), srv: httptest.NewUnstartedServer(nil)}
	b.resource = "https://" + b.srv.Listener.Addr().String() + "/mcp"
	g, err := agent.New(agent.Config{
		Resource:             b.resource,
		AuthorizationServers: []string{b.as.srv.URL},
		Agents: []config.Agent{
			{Name: "build-bot", Issuer: b.as.srv.URL, ClientID: "build-bot", Owner: "ops", Customer: "acme"},
			{Name: "globex-bot", Issuer: b.as.srv.URL, ClientID: "globex-bot", Owner: "ops", Customer: "globex"},
		},
		HTTPClient: b.as.srv.Client(),
	})
	if err != nil {
		t.Fatal(err)
	}
	h, err := NewHTTPSHandler(s, g, HTTPSOptions{})
	if err != nil {
		t.Fatal(err)
	}
	b.srv.Config.Handler = h
	b.srv.StartTLS()
	t.Cleanup(func() {
		CloseSessions(s)
		b.srv.Close()
	})
	return b
}

// agentClient is an agent's MCP session with the broker, and the progress
// notifications it received.
type agentClient struct {
	cs       *mcp.ClientSession
	progress chan *mcp.ProgressNotificationParams
}

// connect connects the registered agent client to the broker over HTTPS
// with a token of its own.
func (b *clusterBroker) connect(t *testing.T, client string) *agentClient {
	t.Helper()
	a := &agentClient{progress: make(chan *mcp.ProgressNotificationParams, 100)}
	hc := &http.Client{Transport: withBearer{b.as.token(t, client, b.resource), b.srv.Client().Transport}}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: client, Version: "test"}, &mcp.ClientOptions{
		ProgressNotificationHandler: func(_ context.Context, req *mcp.ProgressNotificationClientRequest) {
			a.progress <- req.Params
		},
	}).Connect(t.Context(), &mcp.StreamableClientTransport{Endpoint: b.resource, HTTPClient: hc}, nil)
	if err != nil {
		t.Fatal(err)
	}
	a.cs = cs
	t.Cleanup(func() { _ = cs.Close() })
	return a
}

// call calls subscribe with token after the position.
func (a *agentClient) call(ctx context.Context, token string, after uint64, kinds ...string) (*mcp.CallToolResult, error) {
	return a.cs.CallTool(ctx, &mcp.CallToolParams{
		Meta: mcp.Meta{"progressToken": token, metaAfter: after},
		Name: "subscribe", Arguments: map[string]any{"kinds": kinds},
	})
}

// subscribe calls subscribe with token after the position, and returns
// the events it was sent, in order, and the position to resume after.
func (a *agentClient) subscribe(t *testing.T, token string, after uint64, kinds ...string) ([]delivered, uint64) {
	t.Helper()
	res, err := a.call(t.Context(), token, after, kinds...)
	return a.received(t, token, res, err)
}

// received returns the events a subscribe call with token that returned
// res was sent, in order, and the position to resume after.
func (a *agentClient) received(t *testing.T, token string, res *mcp.CallToolResult, err error) ([]delivered, uint64) {
	t.Helper()
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	if res.IsError {
		t.Fatalf("subscribe: %s", text(res))
	}
	pos, ok := res.Meta[metaPosition].(float64)
	if !ok {
		t.Fatalf("subscribe returned no position: %v", res.Meta)
	}
	// Notifications may be handled after the result: take those up to the
	// position returned, which are all the call sent.
	var got []delivered
	for len(got) == 0 || got[len(got)-1].Position < uint64(pos) {
		var p *mcp.ProgressNotificationParams
		select {
		case p = <-a.progress:
		case <-t.Context().Done():
			t.Fatalf("got %v, and no notification up to the position %v", got, pos)
		}
		var d delivered
		if err := json.Unmarshal([]byte(p.Message), &d); err != nil {
			t.Fatalf("message %q: %v", p.Message, err)
		}
		if p.ProgressToken != token || p.Progress != float64(d.Position) {
			t.Fatalf("notification %+v of event %+v, on another token than %s", p, d, token)
		}
		got = append(got, d)
	}
	return got, uint64(pos)
}

// noMoreNotifications fails if a notification is waiting.
func (a *agentClient) noMoreNotifications(t *testing.T) {
	t.Helper()
	select {
	case p := <-a.progress:
		t.Errorf("an extra notification: %+v", p)
	default:
	}
}

// register registers the agent and returns its session's id.
func (a *agentClient) register(t *testing.T) string {
	t.Helper()
	var out registerOut
	call(t, a.cs, "register", map[string]any{}, &out)
	return out.SessionID
}

func (a *agentClient) heartbeat(t *testing.T, session string) {
	t.Helper()
	var out heartbeatOut
	call(t, a.cs, "heartbeat", map[string]any{"session_id": session}, &out)
}

// appendRaised appends a blocker raised by caller to its customer's log
// and returns the blocker's id.
func appendRaised(t *testing.T, store eventlog.Store, caller Caller) string {
	t.Helper()
	e := raisedEvent(t, caller, nil)
	head, err := store.Head(t.Context(), caller.Customer)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Append(t.Context(), head, []eventlog.Event{e.Seal(head)}); err != nil {
		t.Fatal(err)
	}
	return e.Subject
}

func positionsOf(ds []delivered) []uint64 {
	out := make([]uint64, 0, len(ds))
	for _, d := range ds {
		out = append(out, d.Position)
	}
	return out
}

// Two agents of two customers on one broker over HTTPS: each one's
// subscription delivers its own customer's events of its kinds and never
// the other's, and calls that resume after the position returned, across
// a lost connection, deliver each event once. The log is SQLite and
// Postgres in turn.
func TestIntegrationSubscribeKeepsEachAgentToItsCustomer(t *testing.T) {
	for name, open := range map[string]func(*testing.T) eventlog.Store{
		"sqlite": subscribeSQLite, "postgres": subscribePostgres,
	} {
		t.Run(name, func(t *testing.T) { testSubscribeAcrossCustomers(t, open(t)) })
	}
}

func testSubscribeAcrossCustomers(t *testing.T, store eventlog.Store) {
	b := startClusterBroker(t, store)
	acme, globex := b.connect(t, "build-bot"), b.connect(t, "globex-bot")
	acmeSession, globexSession := acme.register(t), globex.register(t)
	acme.heartbeat(t, acmeSession)
	globex.heartbeat(t, globexSession)
	acmeBlocker := appendRaised(t, store, buildBot)
	globexBlocker := appendRaised(t, store, Caller{Customer: "globex", Agent: "globex-bot", Owner: "ops"})
	globex.heartbeat(t, globexSession)

	// Each agent gets its own customer's events, and nothing of the other's.
	theirs := map[*agentClient][]string{
		acme: {globexSession, globexBlocker, "globex"}, globex: {acmeSession, acmeBlocker, "acme"},
	}
	for a, want := range map[*agentClient][]uint64{acme: {1, 2, 3}, globex: {1, 2, 3, 4}} {
		got, pos := a.subscribe(t, "all", 0, "agent", "blocker")
		if !slices.Equal(positionsOf(got), want) || pos != want[len(want)-1] {
			t.Errorf("delivered %v up to %d, want %v", positionsOf(got), pos, want)
		}
		for _, d := range got {
			msg, err := json.Marshal(d)
			if err != nil {
				t.Fatal(err)
			}
			for _, other := range theirs[a] {
				if strings.Contains(string(msg), other) {
					t.Errorf("an agent got the other customer's %q: %s", other, msg)
				}
			}
			if strings.Contains(string(msg), questionMark) || strings.Contains(string(msg), sealedMark) {
				t.Errorf("a blocker's sealed content was sent: %s", msg)
			}
		}
	}

	// Only the kinds asked for.
	got, pos := acme.subscribe(t, "blockers", 0, "blocker")
	if len(got) != 1 || got[0].Subject != acmeBlocker || got[0].Kind != "blocker" || pos != 3 {
		t.Errorf("acme's blockers: %+v up to %d, want its one blocker at 3", got, pos)
	}

	// A call waits for the next event; another customer's does not end it.
	type result struct {
		res *mcp.CallToolResult
		err error
	}
	done := make(chan result, 1)
	go func() {
		res, err := acme.call(t.Context(), "wait", 3, "agent", "blocker")
		done <- result{res, err}
	}()
	globex.heartbeat(t, globexSession)
	acme.heartbeat(t, acmeSession)
	r := <-done
	got, pos = acme.received(t, "wait", r.res, r.err)
	if !slices.Equal(positionsOf(got), []uint64{4}) || pos != 4 {
		t.Errorf("the waiting call delivered %v up to %d, want acme's heartbeat at 4", positionsOf(got), pos)
	}

	// The connection is lost while a call waits; events come in the
	// meantime; the agent connects again and resumes after the last
	// position it received.
	ctx, cancel := context.WithCancel(t.Context())
	lost := make(chan error, 1)
	go func() {
		_, err := acme.call(ctx, "lost", 4, "agent", "blocker")
		lost <- err
	}()
	cancel()
	if err := <-lost; err == nil {
		t.Fatal("the cancelled call succeeded")
	}
	_ = acme.cs.Close()
	acme.noMoreNotifications(t)
	acmeAgain := b.connect(t, "build-bot")
	acmeAgain.heartbeat(t, acmeSession)
	appendRaised(t, store, buildBot)
	globex.heartbeat(t, globexSession)
	got, pos = acmeAgain.subscribe(t, "resumed", 4, "agent", "blocker")
	if !slices.Equal(positionsOf(got), []uint64{5, 6}) || pos != 6 {
		t.Errorf("the resumed call delivered %v up to %d, want 5 and 6", positionsOf(got), pos)
	}
	acmeAgain.noMoreNotifications(t)
	globex.noMoreNotifications(t)
}

// subscribeSQLite returns a SQLite log in a temp file, closed when the
// test ends.
func subscribeSQLite(t *testing.T) eventlog.Store {
	t.Helper()
	store, err := sqlite.Open(t.Context(), filepath.Join(t.TempDir(), "events.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

// subscribePostgres returns a Postgres log in a schema of its own, with
// its own owner and app roles, connected as the app role, under
// row-level security. All of it is dropped when the test ends.
func subscribePostgres(t *testing.T) eventlog.Store {
	t.Helper()
	const dsnEnv = "DISPATCHYARD_TEST_POSTGRES_DSN"
	dsn := os.Getenv(dsnEnv)
	if dsn == "" {
		if os.Getenv("CI") == "true" {
			t.Fatalf("%s is not set; CI must provide a Postgres", dsnEnv)
		}
		t.Skipf("%s is not set; run `make pg-up` and `eval \"$(make -s pg-env)\"` to run the Postgres tests", dsnEnv)
	}
	ctx := t.Context()
	super, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	suffix := make([]byte, 6)
	_, _ = rand.Read(suffix)
	sfx := hex.EncodeToString(suffix)
	schema, owner, app := "dy_sub_"+sfx, "dy_sub_owner_"+sfx, "dy_sub_app_"+sfx
	id := func(s string) string { return pgx.Identifier{s}.Sanitize() }
	t.Cleanup(func() {
		ctx := context.Background()
		for _, sql := range []string{"DROP SCHEMA IF EXISTS " + id(schema) + " CASCADE",
			"DROP ROLE IF EXISTS " + id(app), "DROP ROLE IF EXISTS " + id(owner)} {
			if _, err := super.Exec(ctx, sql); err != nil {
				t.Errorf("clean up: %s: %v", sql, err)
			}
		}
		_ = super.Close(ctx)
	})
	for _, sql := range []string{"CREATE ROLE " + id(owner) + " LOGIN PASSWORD 'test'",
		"CREATE ROLE " + id(app) + " LOGIN PASSWORD 'test'",
		"CREATE SCHEMA " + id(schema) + " AUTHORIZATION " + id(owner)} {
		if _, err := super.Exec(ctx, sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	cfg.User, cfg.Password = owner, "test"
	ownerConn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer ownerConn.Close(ctx) //nolint:errcheck // test setup
	if err := postgres.Setup(ctx, ownerConn, schema, app); err != nil {
		t.Fatal(err)
	}
	appCfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	appCfg.ConnConfig.User, appCfg.ConnConfig.Password = app, "test"
	pool, err := pgxpool.NewWithConfig(ctx, appCfg)
	if err != nil {
		t.Fatal(err)
	}
	store, err := postgres.New(ctx, pool, schema)
	if err != nil {
		pool.Close()
		t.Fatal(err)
	}
	// Registered after the roles' clean-up, so it runs before it.
	t.Cleanup(func() {
		store.Close()
		pool.Close()
	})
	return store
}
