//go:build integration

package delegation_test

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/marcelomatao/dispatchyard/internal/blocker"
	"github.com/marcelomatao/dispatchyard/internal/blocker/answer"
	"github.com/marcelomatao/dispatchyard/internal/blocker/delegation"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/identity/role"
	"github.com/marcelomatao/dispatchyard/internal/store/postgres"
	"github.com/marcelomatao/dispatchyard/internal/store/sqlite"
	"github.com/marcelomatao/dispatchyard/internal/views"
)

// TestIntegrationNoWayAboveTheLevelLimits tries, on each real log, every
// way an admin, an operator or a manager agent could reach an answer above
// the fixed limits of phase 1 through the delegations and the signer: the
// delegations are written to the log, read back by another service as a
// second broker would, and the answers signed and verified from them.
func TestIntegrationNoWayAboveTheLevelLimits(t *testing.T) {
	for name, open := range map[string]func(*testing.T) eventlog.Store{
		"sqlite": sqliteLog, "postgres": postgresLog,
	} {
		t.Run(name, func(t *testing.T) { noWayAboveTheLimits(t, open(t)) })
	}
}

func noWayAboveTheLimits(t *testing.T, store eventlog.Store) {
	ctx := t.Context()
	clock := &fakeClock{t: now}
	opts := delegation.Options{Clock: clock.Now, Registered: registered}
	s := delegation.NewService(store, opts)

	// An admin cannot delegate any level but C, and nobody else can
	// delegate at all, not even an operator who may answer D.
	for _, l := range []blocker.Level{0, blocker.LevelA, blocker.LevelB, blocker.LevelD, blocker.LevelD + 1} {
		req := stagingRequest()
		req.MaxLevel = l
		if _, err := s.Delegate(ctx, admin, req); !errors.Is(err, delegation.ErrInvalid) {
			t.Errorf("an admin delegating level %d: %v, want ErrInvalid", l, err)
		}
	}
	for _, id := range []role.Identity{
		role.NewIdentity("op@example.com", role.LevelD, role.Operator),
		role.NewIdentity("v@example.com", 0, role.Viewer),
		role.NewIdentity("au@example.com", 0, role.Auditor),
	} {
		if _, err := s.Delegate(ctx, id, stagingRequest()); !errors.Is(err, delegation.ErrForbidden) {
			t.Errorf("%s delegating: %v, want ErrForbidden", id.Name, err)
		}
	}
	if head, err := store.Head(ctx, "acme"); err != nil || head.Seq != 0 {
		t.Fatalf("refused delegations reached the log: head %d, %v", head.Seq, err)
	}

	// An admin delegates C for the deployer; another build's log claims D
	// for the tester.
	d, err := s.Delegate(ctx, admin, delegation.Request{
		Customer: "acme", Agent: "release-manager", MaxLevel: blocker.LevelC,
		Scope: delegation.Scope{Agents: []string{"deployer"}}, ExpiresAt: now.Add(24 * time.Hour),
	})
	if err != nil {
		t.Fatal(err)
	}
	forged := appendGrantClaimingD(t, store, "tester")

	// A second broker reads them from the log.
	other := delegation.NewService(store, opts)
	list, err := other.List(ctx, "acme")
	if err != nil || len(list) != 2 || list[0].ID != d.ID || list[1].ID != forged {
		t.Fatalf("List = %+v, %v", list, err)
	}
	tests := []struct {
		name    string
		blocker blocker.Blocker
		want    bool
	}{
		{"level C in scope", blockerAt("deployer", blocker.LevelC), true},
		{"level C out of scope", blockerAt("builder", blocker.LevelC), false},
		{"level D in scope", blockerAt("deployer", blocker.LevelD), false},
		{"level B in scope", blockerAt("deployer", blocker.LevelB), false},
		{"level A in scope", blockerAt("deployer", blocker.LevelA), false},
		{"level C under the delegation claiming D", blockerAt("tester", blocker.LevelC), false},
		{"level D under the delegation claiming D", blockerAt("tester", blocker.LevelD), false},
	}
	for _, tc := range tests {
		if _, ok, err := other.MayAnswer(ctx, manager, tc.blocker); err != nil || ok != tc.want {
			t.Errorf("MayAnswer, %s = %v, %v; want %v", tc.name, ok, err, tc.want)
		}
	}

	// The signer keeps the same limits for the answerer the delegation
	// gives, and the answer it signs holds for its own blocker only.
	signer, keys := testSigner(t)
	c := blockerAt("deployer", blocker.LevelC)
	good, err := signer.Sign(agentRequest(d, c), now)
	if err != nil {
		t.Fatal(err)
	}
	if err := answer.Verify(good, c, now, keys); err != nil {
		t.Errorf("Verify of the answer at C: %v", err)
	}
	if err := answer.Verify(good, blockerAt("deployer", blocker.LevelD), now, keys); !errors.Is(err, answer.ErrChangedBlocker) {
		t.Errorf("Verify of the answer signed for C, presented for D: %v, want ErrChangedBlocker", err)
	}
	for _, l := range []blocker.Level{blocker.LevelA, blocker.LevelB, blocker.LevelD} {
		if _, err := signer.Sign(agentRequest(d, blockerAt("deployer", l)), now); !errors.Is(err, answer.ErrNotAllowed) {
			t.Errorf("Sign at level %s: %v, want ErrNotAllowed", l, err)
		}
	}
	claimingD := list[1]
	if _, err := signer.Sign(agentRequest(claimingD, blockerAt("tester", blocker.LevelC)), now); !errors.Is(err, answer.ErrNotAllowed) {
		t.Errorf("Sign under the delegation claiming D: %v, want ErrNotAllowed", err)
	}

	// Once revoked, the delegation answers nothing.
	if _, err := s.Revoke(ctx, admin, "acme", d.ID); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := other.MayAnswer(ctx, manager, c); err != nil || ok {
		t.Errorf("MayAnswer after the revocation = %v, %v", ok, err)
	}
}

// appendGrantClaimingD appends to acme's log a delegation to the release
// manager claiming level D for agent, as a build without the limits could
// have written it, and returns its id.
func appendGrantClaimingD(t *testing.T, store eventlog.Store, agent string) string {
	t.Helper()
	id := "dlg_forged"
	data, err := json.Marshal(map[string]any{
		"delegation_id": id, "agent": "release-manager", "max_level": "D", "agents": []string{agent},
		"expires_at": now.Add(24 * time.Hour).Format(time.RFC3339),
	})
	if err != nil {
		t.Fatal(err)
	}
	e := eventlog.Event{
		ID: "evt_forged", Source: "/delegations", Type: delegation.GrantedType, Subject: id, Time: now,
		DataContentType: "application/json", Data: data, Customer: "acme", Actor: "person:root@example.com",
		SchemaVersion: 1,
	}
	r := views.New(store, "acme", delegation.NewView)
	if _, err := r.Append(t.Context(), func(*delegation.View) ([]eventlog.Event, error) {
		return []eventlog.Event{e}, nil
	}); err != nil {
		t.Fatal(err)
	}
	return id
}

// sqliteLog returns a SQLite log in a temp file, closed when the test ends.
func sqliteLog(t *testing.T) eventlog.Store {
	t.Helper()
	store, err := sqlite.Open(t.Context(), filepath.Join(t.TempDir(), "events.db"))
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
	schema, owner, app := "dy_dlg_"+sfx, "dy_dlg_owner_"+sfx, "dy_dlg_app_"+sfx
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
