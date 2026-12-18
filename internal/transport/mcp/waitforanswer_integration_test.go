//go:build integration

package mcptransport

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/marcelomatao/dispatchyard/internal/blocker"
	"github.com/marcelomatao/dispatchyard/internal/blocker/answer"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/identity/role"
	"github.com/marcelomatao/dispatchyard/internal/store/sqlite"
)

// The tests below drop an agent's connection to the broker's socket at each
// point of waiting for an answer, and check that the agent, on a new
// connection, ends up with the one signed answer recorded, which
// answer.Verify accepts against the blocker the broker sent it before the
// answer existed.

// patience bounds every step a test waits for, so a broken broker fails
// the test instead of hanging it.
const patience = 20 * time.Second

// watchedStore is a log that tells the test when the broker starts and ends
// waiting on it, and that can hold a wait that has seen a new event from
// returning until the test lets it go.
type watchedStore struct {
	eventlog.Store
	waiting  chan struct{} // a wait started
	returned chan struct{} // a wait returned

	mu   sync.Mutex
	hold chan struct{} // nil: none held
}

func newWatchedStore(s eventlog.Store) *watchedStore {
	return &watchedStore{Store: s, waiting: make(chan struct{}, 64), returned: make(chan struct{}, 64)}
}

func (w *watchedStore) Wait(ctx context.Context, c eventlog.CustomerID, after uint64) error {
	w.waiting <- struct{}{}
	err := w.Store.Wait(ctx, c, after)
	w.mu.Lock()
	hold := w.hold
	w.hold = nil
	w.mu.Unlock()
	if hold != nil && err == nil {
		<-hold
	}
	w.returned <- struct{}{}
	return err
}

// holdNext holds the next wait that sees a new event until release.
func (w *watchedStore) holdNext() (release func()) {
	ch := make(chan struct{})
	w.mu.Lock()
	w.hold = ch
	w.mu.Unlock()
	return sync.OnceFunc(func() { close(ch) })
}

func await(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(patience):
		t.Fatalf("timed out waiting for %s", what)
	}
}

// answerFixture is a broker serving MCP on a socket from a SQLite log, the
// service a person answers through, and the key agents trust.
type answerFixture struct {
	sock    string
	store   *watchedStore
	answers *answer.Service
	trusted *answer.Keys
}

func newAnswerFixture(t *testing.T) *answerFixture {
	t.Helper()
	db, err := sqlite.Open(t.Context(), filepath.Join(t.TempDir(), "events.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	keys := testKeys(t)
	seed := sha256.Sum256([]byte("test answer key"))
	signer, err := answer.NewSigner(seed[:])
	if err != nil {
		t.Fatal(err)
	}
	trusted, err := answer.NewKeys(signer.PublicKey())
	if err != nil {
		t.Fatal(err)
	}
	store := newWatchedStore(db)
	return &answerFixture{
		sock: serveWithLog(t, ServerOptions{
			Version: "test", Log: store, Keys: keys, Signer: signer, AnswerWait: time.Minute,
		}),
		store:   store,
		answers: answer.NewService(db, keys, signer, answer.ServiceOptions{}),
		trusted: trusted,
	}
}

// answer records ana's answer "yes" to blocker id, as the board does.
func (f *answerFixture) answer(t *testing.T, id string) answer.Answer {
	t.Helper()
	a, err := f.answers.Answer(t.Context(), answer.Given{
		Customer: LocalCustomer, BlockerID: id, Option: "yes", Reason: "the tests pass",
		By: answer.PersonAnswerer(role.NewIdentity("ana@example.com", role.LevelD, role.Operator),
			"https://id.example.com", "user-123"),
		SignIn: answer.SignIn{Method: answer.OIDC, At: time.Now().Add(-time.Minute)},
	})
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// answersRecorded counts the answers to blocker id in the log.
func (f *answerFixture) answersRecorded(t *testing.T, id string) int {
	t.Helper()
	events, err := f.store.Read(t.Context(), LocalCustomer, 1, 1000)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, e := range events {
		if e.Type == answer.RecordedType && e.Subject == id {
			n++
		}
	}
	return n
}

// agentConn is one connection of the agent to the broker's socket, which
// the test can drop as a network failure would: its sockets close under
// the client, with no goodbye.
type agentConn struct {
	cs *mcp.ClientSession

	mu    sync.Mutex
	conns []net.Conn
}

func dial(t *testing.T, sock string) *agentConn {
	t.Helper()
	a := &agentConn{}
	client := &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			c, err := d.DialContext(ctx, "unix", sock)
			if err == nil {
				a.mu.Lock()
				a.conns = append(a.conns, c)
				a.mu.Unlock()
			}
			return c, err
		},
	}}
	ctx, cancel := context.WithTimeout(t.Context(), patience)
	defer cancel()
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test-agent", Version: "test"}, nil).
		Connect(ctx, &mcp.StreamableClientTransport{
			Endpoint: "http://localhost" + Path, HTTPClient: client, MaxRetries: -1,
		}, nil)
	if err != nil {
		t.Fatal(err)
	}
	a.cs = cs
	t.Cleanup(func() { _ = cs.Close() })
	return a
}

// drop closes the connection's sockets.
func (a *agentConn) drop() {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, c := range a.conns {
		_ = c.Close()
	}
}

// wait calls wait_for_answer for blocker id, asking for version 2 output.
func (a *agentConn) wait(ctx context.Context, id string, timeoutSeconds int) (waitForAnswerOut, error) {
	args := map[string]any{"blocker_id": id, "output_version": "v2"}
	if timeoutSeconds > 0 {
		args["timeout_seconds"] = timeoutSeconds
	}
	ctx, cancel := context.WithTimeout(ctx, patience)
	defer cancel()
	res, err := a.cs.CallTool(ctx, &mcp.CallToolParams{Name: "wait_for_answer", Arguments: args})
	if err != nil {
		return waitForAnswerOut{}, err
	}
	if res.IsError {
		return waitForAnswerOut{}, errors.New(text(res))
	}
	b, err := json.Marshal(res.StructuredContent)
	if err != nil {
		return waitForAnswerOut{}, err
	}
	var out waitForAnswerOut
	err = json.Unmarshal(b, &out)
	return out, err
}

// agent is what the agent keeps across its connections: the blocker it
// raised, as the broker first sent it, and every answer it received.
type waitingAgent struct {
	t       *testing.T
	f       *answerFixture
	id      string
	blocker blocker.Blocker
	got     []answer.Wire
}

// raise registers on c, raises a blocker and keeps the broker's copy of it
// from a first wait, before any answer exists.
func raise(t *testing.T, f *answerFixture, c *agentConn) *waitingAgent {
	t.Helper()
	var reg registerOut
	call(t, c.cs, "register", map[string]any{"label": "release"}, &reg)
	var raised raiseBlockerOut
	call(t, c.cs, "raise_blocker", map[string]any{
		"session_id": reg.SessionID, "question": "Ship the release? token=ghp_FAKEexample000000000000000000000000X",
		"holds_up": "the release", "level": "C", "options": []string{"yes", "no"},
		"evidence": []map[string]any{{"seen_at": time.Now().Add(-time.Minute).Format(time.RFC3339Nano), "text": "tests pass"}},
	}, &raised)
	first, err := c.wait(t.Context(), raised.BlockerID, 1)
	if err != nil {
		t.Fatal(err)
	}
	if first.State != "pending" || first.Blocker == nil {
		t.Fatalf("first wait = %+v, want pending with the blocker", first)
	}
	b, err := answer.ParseBlockerWire(raised.BlockerID, *first.Blocker)
	if err != nil {
		t.Fatal(err)
	}
	if b.HoldsUp != "the release" || b.Question == "" {
		t.Fatalf("the broker's copy of the blocker: %+v", b)
	}
	return &waitingAgent{t: t, f: f, id: raised.BlockerID, blocker: b}
}

// keep checks an answered result as the agent does before acting on it,
// and keeps its answer.
func (a *waitingAgent) keep(out waitForAnswerOut) {
	a.t.Helper()
	if out.State != "answered" || out.Answer == nil {
		a.t.Fatalf("wait = %+v, want answered", out)
	}
	if out.Blocker == nil || out.Blocker.Fingerprint != answer.FingerprintOf(a.blocker).String() {
		a.t.Errorf("the blocker sent with the answer differs from the first copy: %+v", out.Blocker)
	}
	parsed, err := answer.ParseWire(*out.Answer)
	if err != nil {
		a.t.Fatal(err)
	}
	if err := answer.Verify(parsed, a.blocker, time.Now(), a.f.trusted); err != nil {
		a.t.Errorf("Verify: %v", err)
	}
	a.got = append(a.got, *out.Answer)
}

// check checks the agent ends with the one answer recorded, however often
// it got it.
func (a *waitingAgent) check(recorded answer.Answer) {
	a.t.Helper()
	if len(a.got) == 0 {
		a.t.Fatal("the agent got no answer")
	}
	for i, w := range a.got {
		if w != recorded.Wire() {
			a.t.Errorf("answer %d received differs from the one recorded:\n%+v\n%+v", i, w, recorded.Wire())
		}
	}
	if n := a.f.answersRecorded(a.t, a.id); n != 1 {
		a.t.Errorf("%d answers recorded, want 1", n)
	}
}

// reconnect waits again on a new connection, keeps the answer, and checks
// it is the one recorded.
func (a *waitingAgent) reconnect(recorded answer.Answer) {
	a.t.Helper()
	c := dial(a.t, a.f.sock)
	out, err := c.wait(a.t.Context(), a.id, 0)
	if err != nil {
		a.t.Fatalf("wait after reconnecting: %v", err)
	}
	a.keep(out)
	a.check(recorded)
}

// The connection drops before the blocker is answered; the answer comes
// while the agent is away.
func TestIntegrationWaitForAnswerDroppedBeforeTheAnswer(t *testing.T) {
	f := newAnswerFixture(t)
	c := dial(t, f.sock)
	a := raise(t, f, c)
	c.drop()
	recorded := f.answer(t, a.id)
	a.reconnect(recorded)
}

// The connection drops while the call waits, and the agent calls again on a
// new one, which ends the dropped call; the answer comes after.
func TestIntegrationWaitForAnswerDroppedWhileWaiting(t *testing.T) {
	f := newAnswerFixture(t)
	c := dial(t, f.sock)
	a := raise(t, f, c)
	drainSignals(f.store)
	done := make(chan error, 1)
	go func() {
		_, err := c.wait(t.Context(), a.id, 0)
		done <- err
	}()
	await(t, f.store.waiting, "the broker to wait")
	c.drop()
	if err := <-done; err == nil {
		t.Fatal("the call on the dropped connection succeeded")
	}
	again := dial(t, f.sock)
	got := make(chan waitForAnswerOut, 1)
	go func() {
		out, err := again.wait(t.Context(), a.id, 0)
		if err != nil {
			t.Error(err)
		}
		got <- out
	}()
	// The new call ends the one the dropped connection left open.
	await(t, f.store.returned, "the broker to end the dropped call")
	recorded := f.answer(t, a.id)
	a.keep(<-got)
	a.check(recorded)
}

// The answer is recorded while the call waits, and the connection drops
// before the broker sends it.
func TestIntegrationWaitForAnswerDroppedBeforeDelivery(t *testing.T) {
	f := newAnswerFixture(t)
	c := dial(t, f.sock)
	a := raise(t, f, c)
	drainSignals(f.store)
	done := make(chan error, 1)
	go func() {
		_, err := c.wait(t.Context(), a.id, 0)
		done <- err
	}()
	await(t, f.store.waiting, "the broker to wait")
	release := f.store.holdNext()
	defer release()
	recorded := f.answer(t, a.id)
	c.drop()
	if err := <-done; err == nil {
		t.Fatal("the call on the dropped connection succeeded")
	}
	release()
	await(t, f.store.returned, "the held wait to return")
	a.reconnect(recorded)
}

// The answer is delivered, then the connection drops; the agent asks again
// and gets the same answer, not a second one.
func TestIntegrationWaitForAnswerDroppedAfterDelivery(t *testing.T) {
	f := newAnswerFixture(t)
	c := dial(t, f.sock)
	a := raise(t, f, c)
	drainSignals(f.store)
	got := make(chan waitForAnswerOut, 1)
	go func() {
		out, err := c.wait(t.Context(), a.id, 0)
		if err != nil {
			t.Error(err)
		}
		got <- out
	}()
	await(t, f.store.waiting, "the broker to wait")
	recorded := f.answer(t, a.id)
	a.keep(<-got)
	c.drop()
	a.reconnect(recorded)
}

// drainSignals forgets the waits of calls before the test's.
func drainSignals(w *watchedStore) {
	for {
		select {
		case <-w.waiting:
		case <-w.returned:
		default:
			return
		}
	}
}
