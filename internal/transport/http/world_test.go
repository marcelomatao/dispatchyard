package httptransport

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/spiffe/go-spiffe/v2/spiffeid"

	"github.com/marcelomatao/dispatchyard/internal/agentsession"
	"github.com/marcelomatao/dispatchyard/internal/blocker"
	"github.com/marcelomatao/dispatchyard/internal/blocker/answer"
	"github.com/marcelomatao/dispatchyard/internal/customer"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/identity/machine"
	"github.com/marcelomatao/dispatchyard/internal/identity/oidc"
	"github.com/marcelomatao/dispatchyard/internal/join"
	"github.com/marcelomatao/dispatchyard/internal/judgment"
	"github.com/marcelomatao/dispatchyard/internal/learned"
	"github.com/marcelomatao/dispatchyard/internal/lease"
	"github.com/marcelomatao/dispatchyard/internal/resource"
	"github.com/marcelomatao/dispatchyard/internal/rules"
	"github.com/marcelomatao/dispatchyard/internal/sealing"
	"github.com/marcelomatao/dispatchyard/internal/store/memory"
)

// boardNow is when the board's tests start.
var boardNow = time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)

// testClock is a clock that moves only when the test moves it.
type testClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *testClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// world is one broker's services on one log in memory, with customers
// "local" and "acme" configured, and the board on them.
type world struct {
	clock     *testClock
	store     *memory.Store
	keys      *sealing.Keyring
	board     Board
	sessions  *agentsession.Service
	resources *resource.Service
	blockers  *blocker.Service
	answers   *answer.Service
	joins     *join.Service
	leases    *lease.Service
}

func newWorld(t *testing.T) *world {
	t.Helper()
	store := memory.New()
	m, err := sealing.GenerateMasterKey(filepath.Join(t.TempDir(), "master.key"))
	if err != nil {
		t.Fatal(err)
	}
	keys := sealing.NewKeyring(m, sealing.NewMemoryKeyStore())
	signer, err := answer.NewSigner(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	w := &world{clock: &testClock{now: boardNow}, store: store, keys: keys}
	customers, err := customer.NewService(store, customer.Options{
		Clock: w.clock.Now, Configured: []eventlog.CustomerID{"local", "acme"},
	})
	if err != nil {
		t.Fatal(err)
	}
	w.sessions = agentsession.New(store, agentsession.Options{Clock: w.clock.Now})
	w.resources = resource.NewService(store, w.clock.Now)
	w.leases = lease.NewService(store, lease.Options{Clock: w.clock.Now})
	w.blockers = blocker.NewService(store, keys, blocker.Options{Clock: w.clock.Now})
	w.answers = answer.NewService(store, keys, signer, answer.ServiceOptions{Clock: w.clock.Now})
	td := spiffeid.RequireTrustDomainFromString("dy.example.test")
	caCert, caKey, err := machine.GenerateCA(td, boardNow, 365*24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	ca, err := machine.NewCA(td, caCert, caKey)
	if err != nil {
		t.Fatal(err)
	}
	if w.joins, err = join.NewService(store, join.Options{CA: ca, Clock: w.clock.Now}); err != nil {
		t.Fatal(err)
	}
	w.board = Board{Customers: customers, Blockers: w.answers, Sessions: w.sessions, Resources: w.resources, Events: store,
		Leases: w.leases,
		Joins:  w.joins, Clock: w.clock.Now,
		Rules:   rules.NewService(store, keys, rules.Options{Clock: w.clock.Now}),
		Notes:   judgment.NewNotesService(store, keys, w.clock.Now),
		Learned: learned.NewService(store, w.clock.Now),
	}
	return w
}

// register registers a session of agent name of customer c, and returns
// its id.
func (w *world) register(t *testing.T, c eventlog.CustomerID, name, label string) string {
	t.Helper()
	s, err := w.sessions.Register(t.Context(), agentsession.Agent{Customer: c, Name: name, Owner: "ana"}, label)
	if err != nil {
		t.Fatal(err)
	}
	return s.ID
}

// raise raises in. It registers a session of build-bot of customer c
// for it when in names none, and returns the blocker's id.
func (w *world) raise(t *testing.T, c eventlog.CustomerID, in blocker.Input) string {
	t.Helper()
	if in.SessionID == "" {
		in.SessionID = w.register(t, c, "build-bot", "")
	}
	if in.HoldsUp == "" {
		in.HoldsUp = "the release"
	}
	if in.Evidence == nil {
		in.Evidence = []blocker.EvidenceInput{{SeenAt: w.clock.Now().Add(-time.Minute).Format(time.RFC3339), Text: "tests pass"}}
	}
	r, err := w.blockers.Raise(t.Context(), blocker.Caller{Agent: "build-bot", Customer: c}, in)
	if err != nil {
		t.Fatal(err)
	}
	return r.ID
}

// blockerInput is a level C blocker in session s asking question.
func blockerInput(s, question string) blocker.Input {
	return blocker.Input{SessionID: s, Question: question, Options: []string{"yes", "no"}, Level: "C"}
}

// raiseSimple raises a blocker of customer "local" at level, with options
// yes and no, and a deadline in deadline unless it is zero.
func (w *world) raiseSimple(t *testing.T, level, question string, deadline time.Duration) string {
	t.Helper()
	in := blocker.Input{Question: question, Options: []string{"yes", "no"}, Level: level}
	if deadline != 0 {
		d := w.clock.Now().Add(deadline).Format(time.RFC3339)
		in.Deadline = &d
	}
	return w.raise(t, "local", in)
}

// answerAs records an answer "yes" to customer local's blocker id, as the
// service would for any caller.
func (w *world) answerAs(t *testing.T, id string) {
	t.Helper()
	ana := testRoles(t).Identity("ana@example.test", []string{"dy-operators"})
	_, err := w.answers.Answer(t.Context(), answer.Given{
		Customer: "local", BlockerID: id, Option: "yes", Reason: "the tests pass",
		By:     answer.PersonAnswerer(ana, "https://id.example.test", "ana"),
		SignIn: answer.SignIn{Method: answer.OIDC, At: w.clock.Now()},
	})
	if err != nil {
		t.Fatal(err)
	}
}

// person is a signed-in person with groups, signed in at authTime.
func person(email string, groups []string, authTime time.Time) fakeSignIn {
	return fakeSignIn{signedIn: true, session: oidc.Session{
		Subject: strings.SplitN(email, "@", 2)[0], Issuer: "https://id.example.test",
		Email: email, EmailVerified: true, Groups: groups, AuthTime: authTime, FormToken: "form-token-of-" + email,
	}}
}

// get GETs target from the board as s.
func (w *world) get(t *testing.T, s fakeSignIn, target string) *httptest.ResponseRecorder {
	t.Helper()
	return w.serve(t, s, http.MethodGet, target, nil, nil)
}

// serve sends a request to the board as s, with form as its body when it
// is not nil.
func (w *world) serve(t *testing.T, s fakeSignIn, method, target string, form url.Values,
	header http.Header,
) *httptest.ResponseRecorder {
	t.Helper()
	var body *strings.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	} else {
		body = strings.NewReader("")
	}
	req := httptest.NewRequestWithContext(t.Context(), method, "https://dy.example.test"+target, body)
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	for k, v := range header {
		req.Header[k] = v
	}
	rec := httptest.NewRecorder()
	NewWebHandler(s, testRoles(t), w.board).ServeHTTP(rec, req)
	return rec
}

// okPage GETs target as s, checks it is a 200 under the strict policy with
// no code of its own, and returns it parsed.
func (w *world) okPage(t *testing.T, s fakeSignIn, target string) page {
	t.Helper()
	rec := w.get(t, s, target)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s = %d:\n%s", target, rec.Code, rec.Body)
	}
	if got := rec.Header().Get("Content-Security-Policy"); got != pagePolicy {
		t.Errorf("GET %s: Content-Security-Policy = %q", target, got)
	}
	p := parsePage(t, rec.Body.String())
	checkNoInlineCode(t, p)
	return p
}
