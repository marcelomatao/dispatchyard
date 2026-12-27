//go:build integration

package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/marcelomatao/dispatchyard/internal/agentsession"
	"github.com/marcelomatao/dispatchyard/internal/blocker"
	"github.com/marcelomatao/dispatchyard/internal/blocker/answer"
	"github.com/marcelomatao/dispatchyard/internal/config"
	"github.com/marcelomatao/dispatchyard/internal/customer"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/identity/role"
	"github.com/marcelomatao/dispatchyard/internal/judgment"
	"github.com/marcelomatao/dispatchyard/internal/learned"
	"github.com/marcelomatao/dispatchyard/internal/learning"
	"github.com/marcelomatao/dispatchyard/internal/lease"
	"github.com/marcelomatao/dispatchyard/internal/replay/replaytest"
	"github.com/marcelomatao/dispatchyard/internal/resource"
	"github.com/marcelomatao/dispatchyard/internal/rules"
	"github.com/marcelomatao/dispatchyard/internal/sealing"
	"github.com/marcelomatao/dispatchyard/internal/views"
)

// The log of a local broker, with its leases, blockers, rules and learned
// values, moves to a cluster's Postgres: every view says there what it said
// here, and the rules and questions open with the cluster's keys.
func TestIntegrationALocalLogMovesToACluster(t *testing.T) {
	const c = eventlog.CustomerID("shop")
	schema, app, ownerDSN, appDSN := emptySchema(t)
	if code, out := migrate(t, schema, app, ownerDSN); code != 0 {
		t.Fatalf("migrate: exit %d:\n%s", code, out)
	}
	dir := t.TempDir()
	from := localBroker(t, filepath.Join(dir, "data"))
	replaytest.Record(t, from.Log, c, 25)
	for _, l := range learning.All(from.Log, nil, lease.DefaultPolicy()) {
		if _, err := l.Learn(t.Context(), c); err != nil {
			t.Fatal(err)
		}
	}
	s, err := agentsession.New(from.Log, agentsession.Options{}).Register(t.Context(), agentsession.Agent{Customer: c, Name: "bot"}, "")
	if err != nil {
		t.Fatal(err)
	}
	raised, err := blocker.NewService(from.Log, from.Keys, blocker.Options{}).Raise(t.Context(), blocker.Caller{Customer: c, Agent: "bot"},
		blocker.Input{SessionID: s.ID, Question: "Ship the release?", HoldsUp: "the release", Level: "A"})
	if err != nil {
		t.Fatal(err)
	}
	admin := role.NewIdentity("root@example.test", role.LevelD, role.Admin)
	rule := rules.Rule{Kind: "retry-flaky-test", Repo: "acme/shop", Options: []string{"retry", "stop"}, Answer: "retry", Reason: "one more run"}
	if _, err := rules.NewService(from.Log, from.Keys, rules.Options{}).Propose(t.Context(), admin, c, []rules.Rule{rule}); err != nil {
		t.Fatal(err)
	}

	log, key := filepath.Join(dir, "shop.log"), filepath.Join(dir, "shop.key")
	if code, out, stderr := runCLI(t, "log", "export", "--data-dir", filepath.Join(dir, "data"), "--out", log, "--key-out", key); code != 0 {
		t.Fatalf("export: exit %d: %s%s", code, out, stderr)
	}
	settings := clusterSettings(t, "https://127.0.0.1:1")
	cluster := filepath.Dir(settings)
	if _, err := sealing.GenerateMasterKey(filepath.Join(cluster, "master.key")); err != nil {
		t.Fatal(err)
	}
	if _, err := answer.GenerateKeyFile(filepath.Join(cluster, "answer.key")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DISPATCHYARD_POSTGRES_DSN", appDSN)
	t.Setenv("DISPATCHYARD_POSTGRES_SCHEMA", schema)
	for range 2 { // the second time it is there already
		if code, out, stderr := runCLI(t, "log", "import", "--config", settings, "--customer", string(c), "--in", log, "--key", key); code != 0 || !strings.Contains(out, "is sound") {
			t.Fatalf("import: exit %d: %s%s", code, out, stderr)
		}
	}

	cfg, err := config.Load(settings, os.Environ())
	if err != nil {
		t.Fatal(err)
	}
	sessions, _, closeSessions, err := openClusterSessions(t.Context(), cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer closeSessions()
	sameView(t, from.Log, sessions.Store, c, "sessions", agentsession.NewView)
	sameView(t, from.Log, sessions.Store, c, "resources", resource.NewView)
	sameView(t, from.Log, sessions.Store, c, "leases", lease.NewView)
	sameView(t, from.Log, sessions.Store, c, "blockers", blocker.NewView)
	sameView(t, from.Log, sessions.Store, c, "rules", rules.NewView)
	sameView(t, from.Log, sessions.Store, c, "judgments", judgment.NewView)
	sameView(t, from.Log, sessions.Store, c, "learned values", learned.NewView)
	there, err := rules.NewService(sessions.Store, sessions.Keys, rules.Options{}).List(t.Context(), c)
	if err != nil || len(there) != 1 || there[0].Waiting == nil || there[0].Waiting.Rule.Reason != rule.Reason {
		t.Errorf("the rules there: %+v, %v", there, err)
	}
	answers := answer.NewService(sessions.Store, sessions.Keys, sessions.Signer, answer.ServiceOptions{})
	if b, _, err := answers.Blocker(t.Context(), c, raised.ID); err != nil || b.Question != "Ship the release?" {
		t.Errorf("the question there: %q, %v", b.Question, err)
	}
	// The cluster's admin then creates the customer, who keeps the log.
	before, err := sessions.Store.Head(t.Context(), c)
	if err != nil {
		t.Fatal(err)
	}
	customers, err := customer.NewService(sessions.Store, customer.Options{Keys: sessions.Keys.(customer.Keys)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := customers.Create(t.Context(), admin, c); err != nil {
		t.Errorf("create the customer there: %v", err)
	}
	if after, err := sessions.Store.Head(t.Context(), c); err != nil || after != before {
		t.Errorf("creating the customer changed the log from %d to %d, %v", before.Seq, after.Seq, err)
	}
	if n := learnedValues(t, sessions.Store, c); n == 0 {
		t.Error("no learned value came along")
	}
}

// sameView checks that a view of c's log says the same on both stores.
func sameView[V views.View](t *testing.T, a, b eventlog.Store, c eventlog.CustomerID, what string, newView func() V) {
	t.Helper()
	var said [2][]byte
	for i, store := range []eventlog.Store{a, b} {
		r := views.New(store, c, newView)
		if err := r.CatchUp(t.Context()); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		var err error
		r.Read(func(v V, _ eventlog.Anchor) { said[i], err = v.Snapshot() })
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	if len(said[0]) == 0 || !bytes.Equal(said[0], said[1]) {
		t.Errorf("%s: %d bytes here and %d there, and they differ", what, len(said[0]), len(said[1]))
	}
}

func learnedValues(t *testing.T, store eventlog.Store, c eventlog.CustomerID) (n int) {
	t.Helper()
	if err := learned.NewService(store, nil).Read(t.Context(), c, func(v *learned.View) { n = len(v.All()) }); err != nil {
		t.Fatal(err)
	}
	return n
}
