//go:build integration

package httptransport

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/marcelomatao/dispatchyard/internal/agentsession"
	"github.com/marcelomatao/dispatchyard/internal/blocker"
	"github.com/marcelomatao/dispatchyard/internal/customer"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/feed"
	"github.com/marcelomatao/dispatchyard/internal/store/postgres"
	"github.com/marcelomatao/dispatchyard/internal/store/sqlite"
)

// The event stream, served as the broker serves it beside the pages, on a
// real log, with two customers and events of every kind: each subscriber
// gets the events it asked for and no others, a subscriber that comes
// back gets what it missed once, and a customer the caller may not see is
// refused. On SQLite, then Postgres under row-level security.
func TestIntegrationEventStream(t *testing.T) {
	for name, open := range map[string]func(*testing.T) eventlog.Store{
		"sqlite": eventsSQLite, "postgres": eventsPostgres,
	} {
		t.Run(name, func(t *testing.T) {
			t.Run("each subscriber gets what it asked for", func(t *testing.T) {
				testStreamsExactly(t, open(t))
			})
			t.Run("a subscriber catches up once", func(t *testing.T) {
				testStreamCatchesUp(t, open(t))
			})
			t.Run("customers outside the caller's scope", func(t *testing.T) {
				testStreamRefusesOtherCustomers(t, open(t))
			})
		})
	}
}

// startBroker serves the pages and the event stream on store, as cluster
// mode does, to bearers headerAuth names, for customers acme and globex.
func startBroker(t *testing.T, store eventlog.Store) *eventsServer {
	t.Helper()
	customers, err := customer.NewService(store, customer.Options{Configured: []eventlog.CustomerID{"acme", "globex"}})
	if err != nil {
		t.Fatal(err)
	}
	s := &eventsServer{ticks: make(chan time.Time)}
	s.h = NewEventsHandler(EventsOptions{Log: store, Customers: customers,
		ticker: func(time.Duration) (<-chan time.Time, func()) { return s.ticks, func() {} }})
	s.srv = httptest.NewServer(NewWebHandler(fakeSignIn{}, testRoles(t), Board{}, WithEvents(Caller{Auth: headerAuth{}}, s.h)))
	t.Cleanup(func() {
		s.h.Close()
		s.srv.Close()
	})
	return s
}

// The events of every kind in both customers' logs, in each log's order.
var (
	kindsInTurn = []string{agentsession.TypeRegistered, blocker.RaisedType, agentsession.TypeHeartbeat,
		blocker.AnsweredType, agentsession.TypeStale, "dev.dispatchyard.sealing.key_destroyed"}
	// sentinel ends each test's events: a type every subscriber here asks for.
	sentinel = map[eventlog.CustomerID]string{"acme": blocker.RaisedType, "globex": blocker.AnsweredType}
)

// logged appends the events of kindsInTurn to c's log, n times, and returns
// their places, as "acme:3", by kind.
func logged(t *testing.T, store eventlog.Store, c eventlog.CustomerID, n int) map[string][]string {
	t.Helper()
	out := make(map[string][]string)
	for range n {
		for _, typ := range kindsInTurn {
			appendEvents(t, store, c, typ)
			head, err := store.Head(t.Context(), c)
			if err != nil {
				t.Fatal(err)
			}
			kind := feed.KindOf(typ)
			out[kind] = append(out[kind], string(c)+":"+strconv.FormatUint(head.Seq, 10))
		}
	}
	return out
}

// until reads st's events until it has one from each customer in ends,
// each the sentinel at the place given, and returns the places of all it
// read, in order.
func until(t *testing.T, st *openStream, ends ...string) []string {
	t.Helper()
	var got []string
	left := slices.Clone(ends)
	for len(left) > 0 {
		ce, _ := st.event(t)
		place := placeOf(ce)
		got = append(got, place)
		if i := slices.Index(left, place); i >= 0 {
			left = slices.Delete(left, i, i+1)
		}
	}
	return got
}

// sentinelOf appends c's sentinel and returns its place.
func sentinelOf(t *testing.T, store eventlog.Store, c eventlog.CustomerID) string {
	t.Helper()
	appendEvents(t, store, c, sentinel[c])
	head, err := store.Head(t.Context(), c)
	if err != nil {
		t.Fatal(err)
	}
	return string(c) + ":" + strconv.FormatUint(head.Seq, 10)
}

// ofCustomer returns the places of c in places, in order.
func ofCustomer(places []string, c eventlog.CustomerID) []string {
	var out []string
	for _, p := range places {
		if strings.HasPrefix(p, string(c)+":") {
			out = append(out, p)
		}
	}
	return out
}

func testStreamsExactly(t *testing.T, store eventlog.Store) {
	s := startBroker(t, store)
	before := map[eventlog.CustomerID]map[string][]string{
		"acme": logged(t, store, "acme", 1), "globex": logged(t, store, "globex", 1),
	}
	blockersOfAcme := s.openAs(t, "viewer", "?kind=blocker&customer=acme&after=acme:0", "")
	agentsAndAnswersOfGlobex := s.openAs(t, "auditor", "?kind=agent&kind=answer&customer=globex&after=globex:0", "")
	everything := s.openAs(t, "operator", "?after=acme:0,globex:0", "")
	for _, st := range []*openStream{blockersOfAcme, agentsAndAnswersOfGlobex, everything} {
		if m := st.next(t); m.data != "" {
			t.Fatalf("first message %+v, want the cursor alone", m)
		}
	}
	after := map[eventlog.CustomerID]map[string][]string{
		"acme": logged(t, store, "acme", 2), "globex": logged(t, store, "globex", 2),
	}
	acmeEnd, globexEnd := sentinelOf(t, store, "acme"), sentinelOf(t, store, "globex")
	want := func(c eventlog.CustomerID, kinds ...string) []string {
		var out []string
		for _, m := range []map[string][]string{before[c], after[c]} {
			for _, k := range kinds {
				out = append(out, m[k]...)
			}
		}
		slices.SortFunc(out, comparePlaces)
		return out
	}

	got := until(t, blockersOfAcme, acmeEnd)
	if w := append(want("acme", "blocker"), acmeEnd); !slices.Equal(got, w) {
		t.Errorf("acme's blockers: got %v, want %v", got, w)
	}
	got = until(t, agentsAndAnswersOfGlobex, globexEnd)
	if w := append(want("globex", "agent", "answer"), globexEnd); !slices.Equal(got, w) {
		t.Errorf("globex's agents and answers: got %v, want %v", got, w)
	}
	got = until(t, everything, acmeEnd, globexEnd)
	for c, end := range map[eventlog.CustomerID]string{"acme": acmeEnd, "globex": globexEnd} {
		if w := append(want(c, "agent", "blocker", "answer"), end); !slices.Equal(ofCustomer(got, c), w) {
			t.Errorf("everything of %s: got %v, want %v", c, ofCustomer(got, c), w)
		}
	}
	if len(got) != len(ofCustomer(got, "acme"))+len(ofCustomer(got, "globex")) {
		t.Errorf("everything: got %v, with events of neither customer", got)
	}
}

func testStreamCatchesUp(t *testing.T, store eventlog.Store) {
	s := startBroker(t, store)
	first := map[eventlog.CustomerID]map[string][]string{
		"acme": logged(t, store, "acme", 1), "globex": logged(t, store, "globex", 1),
	}
	const query = "?kind=blocker&kind=answer&after=acme:0,globex:0"
	st := s.openAs(t, "viewer", query, "")
	st.next(t)
	var got []string
	var last string
	for range 3 {
		ce, id := st.event(t)
		got, last = append(got, placeOf(ce)), id
	}
	st.close()
	later := map[eventlog.CustomerID]map[string][]string{
		"acme": logged(t, store, "acme", 2), "globex": logged(t, store, "globex", 1),
	}
	acmeEnd, globexEnd := sentinelOf(t, store, "acme"), sentinelOf(t, store, "globex")

	st = s.openAs(t, "viewer", query, last)
	if m := st.next(t); m.id != last {
		t.Errorf("the stream resumed at %q, want %q", m.id, last)
	}
	got = append(got, until(t, st, acmeEnd, globexEnd)...)
	for _, c := range []eventlog.CustomerID{"acme", "globex"} {
		var w []string
		for _, m := range []map[string][]string{first[c], later[c]} {
			w = append(w, m["blocker"]...)
			w = append(w, m["answer"]...)
		}
		w = append(w, map[eventlog.CustomerID]string{"acme": acmeEnd, "globex": globexEnd}[c])
		slices.SortFunc(w, comparePlaces)
		if g := ofCustomer(got, c); !slices.Equal(g, w) {
			t.Errorf("%s across both streams: got %v, want every one once: %v", c, g, w)
		}
	}
}

func testStreamRefusesOtherCustomers(t *testing.T, store eventlog.Store) {
	s := startBroker(t, store)
	logged(t, store, "acme", 1)
	logged(t, store, "initech", 1) // a log the broker has, of a customer it does not know
	for query, want := range map[string]int{
		"?customer=initech":                      http.StatusForbidden,
		"?customer=acme&customer=initech":        http.StatusForbidden,
		"?customer=acme&after=initech:1":         http.StatusBadRequest,
		"?customer=acme&kind=agent&kind=machine": http.StatusBadRequest,
	} {
		st := s.openAs(t, "viewer", query, "")
		if st.resp.StatusCode != want {
			t.Errorf("%s: %d, want %d", query, st.resp.StatusCode, want)
		}
	}
	if st := s.openAs(t, "nobody", "", ""); st.resp.StatusCode != http.StatusForbidden {
		t.Errorf("a caller with no role: %d, want 403", st.resp.StatusCode)
	}
	if st := s.openAs(t, "", "", ""); st.resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("no caller: %d, want 401", st.resp.StatusCode)
	}
	// Every customer the caller may see, and only those: initech's log is
	// never read.
	st := s.openAs(t, "viewer", "", "")
	if m := st.next(t); m.id != "acme:6,globex:0" {
		t.Errorf("the default stream starts at %q, want acme and globex only", m.id)
	}
}

// comparePlaces orders places as "acme:3" by customer, then position.
func comparePlaces(a, b string) int {
	ca, pa, _ := strings.Cut(a, ":")
	cb, pb, _ := strings.Cut(b, ":")
	if c := strings.Compare(ca, cb); c != 0 {
		return c
	}
	na, _ := strconv.ParseUint(pa, 10, 64)
	nb, _ := strconv.ParseUint(pb, 10, 64)
	return cmp.Compare(na, nb)
}

// eventsSQLite returns a SQLite log in a temp file, closed when the test
// ends.
func eventsSQLite(t *testing.T) eventlog.Store {
	t.Helper()
	store, err := sqlite.Open(t.Context(), filepath.Join(t.TempDir(), "events.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

// eventsPostgres returns a Postgres log in a schema of its own, with its
// own owner and app roles, connected as the app role, under row-level
// security. All of it is dropped when the test ends.
func eventsPostgres(t *testing.T) eventlog.Store {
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
	schema, owner, app := "dy_evt_"+sfx, "dy_evt_owner_"+sfx, "dy_evt_app_"+sfx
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
