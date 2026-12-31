//go:build integration

package measures_test

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/marcelomatao/dispatchyard/internal/agentsession"
	"github.com/marcelomatao/dispatchyard/internal/blocker"
	"github.com/marcelomatao/dispatchyard/internal/blocker/answer"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/identity/role"
	"github.com/marcelomatao/dispatchyard/internal/measures"
	"github.com/marcelomatao/dispatchyard/internal/sealing"
	"github.com/marcelomatao/dispatchyard/internal/store/postgres"
	"github.com/marcelomatao/dispatchyard/internal/store/sqlite"
)

// start is when the seeded log's first event happens.
var start = time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)

// TestIntegrationMeasuresOnASeededLog seeds a real log through the broker's
// own services, blockers raised by agents and answered by people and by a
// manager agent, for two customers, and reads the measures back from it:
// on SQLite, then on Postgres under row-level security.
func TestIntegrationMeasuresOnASeededLog(t *testing.T) {
	for name, open := range map[string]func(*testing.T) eventlog.Store{
		"sqlite": sqliteLog, "postgres": postgresLog,
	} {
		t.Run(name, func(t *testing.T) { measuresOnASeededLog(t, open(t)) })
	}
}

func measuresOnASeededLog(t *testing.T, store eventlog.Store) {
	b := newBroker(t, store)
	acme := []string{b.raise(t, "acme", "Ship it?"), b.raise(t, "acme", "Tag it?"),
		b.raise(t, "acme", "Merge it?"), b.raise(t, "acme", "Release it?")}
	b.advance(10 * time.Minute)
	b.answer(t, "acme", acme[0], person)
	b.advance(10 * time.Minute)
	b.answer(t, "acme", acme[1], manager)
	b.advance(20 * time.Minute)
	b.answer(t, "acme", acme[2], manager) // acme[3] stays open
	globex := b.raise(t, "globex", "Deploy it?")
	b.advance(5 * time.Minute)
	b.answer(t, "globex", globex, person)
	b.advance(2 * time.Hour)
	b.reverse(t, "acme", acme[1])

	hour := measures.Window{From: start, To: start.Add(time.Hour)}
	for _, tc := range []struct {
		customer eventlog.CustomerID
		window   measures.Window
		blocked  time.Duration
		share    float64
		reversed float64
		count    int
	}{
		{customer: "acme", window: hour, blocked: 20 * time.Minute, share: 2.0 / 3, reversed: 1.0 / 3, count: 3},
		{customer: "globex", window: hour, blocked: 5 * time.Minute, share: 0, count: 1},
		{customer: "acme", window: measures.Window{From: hour.To, To: hour.To.Add(time.Hour)}},
	} {
		ms, err := measures.Compute(t.Context(), store, tc.customer, tc.window)
		if err != nil {
			t.Fatal(err)
		}
		if len(ms) != 7 {
			t.Fatalf("%d measures, want 7", len(ms))
		}
		for _, m := range ms {
			switch m.Key {
			case measures.BlockedTime:
				if m.HasValue != (tc.count > 0) || m.Count != tc.count || m.Value != tc.blocked.Seconds() {
					t.Errorf("%s over %v: blocked time %+v, want %v over %d", tc.customer, tc.window, m, tc.blocked, tc.count)
				}
			case measures.AnsweredWithoutPerson:
				if m.HasValue != (tc.count > 0) || m.Count != tc.count || m.Value != tc.share {
					t.Errorf("%s over %v: answered without a person %+v, want %v of %d", tc.customer, tc.window, m, tc.share, tc.count)
				}
			case measures.AnswersReversed:
				if m.HasValue != (tc.count > 0) || m.Count != tc.count || m.Value != tc.reversed {
					t.Errorf("%s over %v: reversed %+v, want %v of %d", tc.customer, tc.window, m, tc.reversed, tc.count)
				}
			case measures.CoordinationCalls:
				if m.HasValue || m.FedBy != "" || m.Count != 0 {
					t.Errorf("%s over %v: model calls %+v, want none made", tc.customer, tc.window, m)
				}
			default:
				if m.HasValue || m.FedBy == "" {
					t.Errorf("%s: %+v, want no data yet", m.Key, m)
				}
			}
		}
	}
}

var (
	person  = answer.PersonAnswerer(role.NewIdentity("ana@example.com", role.LevelC, role.Operator), "https://id.example.com", "ana")
	manager = answer.Answerer{Kind: answer.ManagerAgent, Name: "release-manager", Issuer: "https://as.example.com",
		Subject: "release-manager", MaxLevel: blocker.LevelC}
)

// broker is the services that write blockers and answers, on one log, at
// a clock the test moves.
type broker struct {
	mu       sync.Mutex
	now      time.Time
	sessions *agentsession.Service
	blockers *blocker.Service
	answers  *answer.Service
}

func newBroker(t *testing.T, store eventlog.Store) *broker {
	t.Helper()
	m, err := sealing.GenerateMasterKey(filepath.Join(t.TempDir(), "master.key"))
	if err != nil {
		t.Fatal(err)
	}
	keys := sealing.NewKeyring(m, sealing.NewMemoryKeyStore())
	signer, err := answer.NewSigner(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	b := &broker{now: start}
	b.sessions = agentsession.New(store, agentsession.Options{Clock: b.clock})
	b.blockers = blocker.NewService(store, keys, blocker.Options{Clock: b.clock})
	b.answers = answer.NewService(store, keys, signer, answer.ServiceOptions{Clock: b.clock})
	return b
}

func (b *broker) clock() time.Time {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.now
}

func (b *broker) advance(d time.Duration) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.now = b.now.Add(d)
}

// raise raises a level C blocker asking question in a new session of
// build-bot of customer c, and returns its id.
func (b *broker) raise(t *testing.T, c eventlog.CustomerID, question string) string {
	t.Helper()
	s, err := b.sessions.Register(t.Context(), agentsession.Agent{Customer: c, Name: "build-bot", Owner: "ana"}, "")
	if err != nil {
		t.Fatal(err)
	}
	r, err := b.blockers.Raise(t.Context(), blocker.Caller{Agent: "build-bot", Customer: c}, blocker.Input{
		SessionID: s.ID, Question: question, Options: []string{"yes", "no"}, HoldsUp: "the release", Level: "C",
		Evidence: []blocker.EvidenceInput{{SeenAt: b.clock().Format(time.RFC3339), Text: "tests pass"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	return r.ID
}

// answer answers customer c's blocker id "yes" as by.
func (b *broker) answer(t *testing.T, c eventlog.CustomerID, id string, by answer.Answerer) {
	t.Helper()
	method := answer.OIDC
	if by.Kind == answer.ManagerAgent {
		method = answer.AgentToken
	}
	if _, err := b.answers.Answer(t.Context(), answer.Given{
		Customer: c, BlockerID: id, Option: "yes", By: by, SignIn: answer.SignIn{Method: method, At: b.clock()},
	}); err != nil {
		t.Fatal(err)
	}
}

// reverse puts ana's answer "no" in place of the one customer c's blocker id
// has.
func (b *broker) reverse(t *testing.T, c eventlog.CustomerID, id string) {
	t.Helper()
	_, st, err := b.answers.Blocker(t.Context(), c, id)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.answers.Reverse(t.Context(), answer.Given{
		Customer: c, BlockerID: id, Option: "no", By: person, SignIn: answer.SignIn{Method: answer.OIDC, At: b.clock()},
	}, st.AnswerSeq); err != nil {
		t.Fatal(err)
	}
}

func sqliteLog(t *testing.T) eventlog.Store {
	t.Helper()
	store, err := sqlite.Open(t.Context(), filepath.Join(t.TempDir(), "measures.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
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
	schema, owner, app := "dy_msr_"+sfx, "dy_msr_owner_"+sfx, "dy_msr_app_"+sfx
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
