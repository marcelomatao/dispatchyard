//go:build integration

package join_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/spiffe/go-spiffe/v2/spiffeid"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/identity/machine"
	"github.com/marcelomatao/dispatchyard/internal/join"
	"github.com/marcelomatao/dispatchyard/internal/store/postgres"
)

type clock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *clock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

func newCA(t *testing.T, td spiffeid.TrustDomain, now time.Time) (*machine.CA, []byte, []byte) {
	t.Helper()
	cert, key, err := machine.GenerateCA(td, now, 365*24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	ca, err := machine.NewCA(td, cert, key)
	if err != nil {
		t.Fatal(err)
	}
	return ca, cert, key
}

// serve serves the join routes of a broker on store over TLS, asking for
// client certificates, and returns a node agent's client for it.
func serve(t *testing.T, store eventlog.Store, ca *machine.CA, clk *clock) *join.Client {
	t.Helper()
	s, err := join.NewService(store, join.Options{CA: ca, Clock: clk.Now})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewUnstartedServer(s.Handler())
	srv.TLS = &tls.Config{MinVersion: tls.VersionTLS13, ClientAuth: tls.RequestClientCert}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(srv.Certificate())
	return &join.Client{Broker: u, Roots: roots}
}

func refused(err error, status int) bool {
	var r *join.RefusedError
	return errors.As(err, &r) && r.Status == status
}

// TestIntegrationJoiningAMachine joins a machine through one broker with
// a code made on another, both on one Postgres log, over real TLS, and
// tries what an attacker would: a reused code, an expired code, an
// expired certificate, and wrong identities: a forged CA's certificate, a
// certificate for a machine that never joined, and another customer's
// machine, which joins and renews as itself only.
func TestIntegrationJoiningAMachine(t *testing.T) {
	store := postgresLog(t)
	clk := &clock{now: time.Now().UTC()}
	td := spiffeid.RequireTrustDomainFromString("dy.example.test")
	ca, caCert, caKey := newCA(t, td, clk.Now())
	brokerA := serve(t, store, ca, clk)
	// The second broker loads the same CA, as every broker of a cluster does.
	caB, err := machine.LoadCA(caCert, caKey)
	if err != nil {
		t.Fatal(err)
	}
	brokerB := serve(t, store, caB, clk)
	admin, err := join.NewService(store, join.Options{CA: ca, Clock: clk.Now})
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	code, _, err := admin.MakeCode(ctx, "acme", "person:root", "builder-1")
	if err != nil {
		t.Fatal(err)
	}
	id, err := brokerB.Join(ctx, code)
	if err != nil {
		t.Fatal(err)
	}
	if id.SPIFFEID != "spiffe://dy.example.test/customer/acme/machine/builder-1" {
		t.Errorf("joined as %s", id.SPIFFEID)
	}

	t.Run("a reused code", func(t *testing.T) {
		for _, b := range []*join.Client{brokerA, brokerB} {
			if _, err := b.Join(ctx, code); !refused(err, http.StatusForbidden) {
				t.Errorf("Join = %v, want 403", err)
			}
		}
	})
	t.Run("an expired code", func(t *testing.T) {
		late, _, err := admin.MakeCode(ctx, "acme", "person:root", "builder-2")
		if err != nil {
			t.Fatal(err)
		}
		clk.Advance(join.DefaultCodeTTL)
		defer clk.Advance(-join.DefaultCodeTTL)
		if _, err := brokerA.Join(ctx, late); !refused(err, http.StatusForbidden) {
			t.Errorf("Join = %v, want 403", err)
		}
	})
	t.Run("an expired certificate", func(t *testing.T) {
		next, err := brokerA.Renew(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		gap := next.Cert.NotAfter.Sub(clk.Now()) + time.Second
		clk.Advance(gap)
		defer clk.Advance(-gap)
		if _, err := brokerB.Renew(ctx, next); !refused(err, http.StatusBadRequest) {
			t.Errorf("Renew = %v, want 400", err)
		}
		id = next
	})
	t.Run("a wrong identity", func(t *testing.T) {
		// A CA of the same trust domain that the brokers do not trust.
		forged, _, _ := newCA(t, td, clk.Now())
		mid, err := machine.ID(td, "acme", "builder-1")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := brokerA.Renew(ctx, issued(t, forged, mid, clk.Now())); !refused(err, http.StatusBadRequest) {
			t.Errorf("a forged CA's certificate: %v, want 400", err)
		}
		// The brokers' own CA, for a machine that never joined.
		ghost, err := machine.ID(td, "acme", "ghost")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := brokerA.Renew(ctx, issued(t, ca, ghost, clk.Now())); !refused(err, http.StatusForbidden) {
			t.Errorf("a machine that never joined: %v, want 403", err)
		}
		// Another customer's code names that customer's machine.
		other, _, err := admin.MakeCode(ctx, "globex", "person:root", "spy")
		if err != nil {
			t.Fatal(err)
		}
		got, err := brokerA.Join(ctx, other)
		if err != nil {
			t.Fatal(err)
		}
		if got.SPIFFEID != "spiffe://dy.example.test/customer/globex/machine/spy" {
			t.Errorf("the code for globex's spy joined as %s", got.SPIFFEID)
		}
		// globex's machine renews as itself, never as acme's.
		renewed, err := brokerB.Renew(ctx, got)
		if err != nil || renewed.SPIFFEID != got.SPIFFEID {
			t.Errorf("Renew = %v, %v", renewed, err)
		}
	})
}

// issued is a certificate ca issues for id, with its key, as a node agent
// would hold it.
func issued(t *testing.T, ca *machine.CA, id spiffeid.ID, now time.Time) *join.Identity {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{}, key)
	if err != nil {
		t.Fatal(err)
	}
	csr, err := x509.ParseCertificateRequest(der)
	if err != nil {
		t.Fatal(err)
	}
	certDER, err := ca.Issue(csr, id, now, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(certDER)
	if err != nil {
		t.Fatal(err)
	}
	return &join.Identity{Key: key, Cert: cert}
}

// postgresLog returns a Postgres log in a schema of its own, with its own
// owner and app roles, connected as the app role, under row-level
// security. All of it is dropped when the test ends.
func postgresLog(t *testing.T) eventlog.Store {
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
	schema, owner, app := "dy_join_"+sfx, "dy_join_owner_"+sfx, "dy_join_app_"+sfx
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
