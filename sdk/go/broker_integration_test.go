//go:build integration

package dispatchyard_test

import (
	"context"
	"crypto/sha256"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/blocker/answer"
	"github.com/marcelomatao/dispatchyard/internal/identity/local"
	"github.com/marcelomatao/dispatchyard/internal/identity/role"
	"github.com/marcelomatao/dispatchyard/internal/sealing"
	"github.com/marcelomatao/dispatchyard/internal/store/sqlite"
	mcptransport "github.com/marcelomatao/dispatchyard/internal/transport/mcp"
	dispatchyard "github.com/marcelomatao/dispatchyard/sdk/go"
	"github.com/marcelomatao/dispatchyard/sdk/go/verify"
)

// A real broker, from a SQLite log, serving MCP on its local socket, and
// the service a person answers through. The test uses the broker's
// packages only to run it and to answer; the agent's side is the SDK's.
type realBroker struct {
	sock    string
	answers *answer.Service
	signer  *answer.Signer
	log     *sqlite.Store
}

func newRealBroker(t *testing.T) *realBroker {
	t.Helper()
	db, err := sqlite.Open(t.Context(), filepath.Join(t.TempDir(), "events.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	m, err := sealing.GenerateMasterKey(filepath.Join(t.TempDir(), "master.key"))
	if err != nil {
		t.Fatal(err)
	}
	keys := sealing.NewKeyring(m, sealing.NewMemoryKeyStore())
	seed := sha256.Sum256([]byte("sdk integration test answer key"))
	signer, err := answer.NewSigner(seed[:])
	if err != nil {
		t.Fatal(err)
	}
	s, err := mcptransport.NewServer(mcptransport.ServerOptions{
		Version: "test", Log: db, Keys: keys, Signer: signer,
		AnswerWait: time.Minute, SubscribeWait: time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	// A short path: a Unix socket's path is limited to about 100 bytes.
	dir, err := os.MkdirTemp("", "dy")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "run", "mcp.sock")
	lis, err := local.Listen(t.Context(), sock, local.Options{})
	if err != nil {
		t.Fatal(err)
	}
	srv := mcptransport.NewSocketServer(s, mcptransport.SocketOptions{})
	done := make(chan error, 1)
	go func() { done <- srv.Serve(lis) }()
	t.Cleanup(func() {
		if err := srv.Shutdown(context.WithoutCancel(t.Context())); err != nil {
			t.Errorf("shutdown: %v", err)
		}
		if err := <-done; !errors.Is(err, http.ErrServerClosed) {
			t.Errorf("serve: %v", err)
		}
	})
	return &realBroker{sock: sock, answers: answer.NewService(db, keys, signer, answer.ServiceOptions{}),
		signer: signer, log: db}
}

// answer records ana's answer to blocker id, as the board does.
func (b *realBroker) answer(t *testing.T, id, option string) {
	t.Helper()
	_, err := b.answers.Answer(t.Context(), answer.Given{
		Customer: mcptransport.LocalCustomer, BlockerID: id, Option: option, Reason: "the tests pass",
		By: answer.PersonAnswerer(role.NewIdentity("ana@example.com", role.LevelD, role.Operator),
			"https://id.example.com", "user-123"),
		SignIn: answer.SignIn{Method: answer.OIDC, At: time.Now().Add(-time.Minute)},
	})
	if err != nil {
		t.Fatal(err)
	}
}

// An agent registers over the socket, raises a blocker with a secret in
// it, and waits; a person answers through the answer service; the agent
// gets the answer checked against its own copy of the blocker and the
// broker's pinned key, and its subscription sees both events.
func TestIntegrationRaiseAnswerWaitOverTheSocket(t *testing.T) {
	b := newRealBroker(t)
	pub := b.signer.PublicKey()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	c, err := dispatchyard.Connect(ctx, dispatchyard.Options{
		Endpoint:    dispatchyard.Socket(b.sock),
		TrustedKeys: []verify.Key{{ID: pub.ID, PublicKey: pub.Key}},
		Version:     "test",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()

	s, err := c.Register(ctx, dispatchyard.RegisterInput{Label: "sdk test"})
	if err != nil {
		t.Fatal(err)
	}

	// Subscribe from the start of the log, collecting events until both
	// the blocker's raising and its answer have come.
	var mu sync.Mutex
	var events []dispatchyard.Event
	subCtx, stopSub := context.WithCancel(ctx)
	subDone := make(chan error, 1)
	start := uint64(0)
	go func() {
		subDone <- c.Subscribe(subCtx, dispatchyard.SubscribeInput{
			Kinds: []dispatchyard.EventKind{dispatchyard.KindBlocker, dispatchyard.KindAnswer}, After: &start,
		}, func(e dispatchyard.Event) error {
			mu.Lock()
			defer mu.Unlock()
			events = append(events, e)
			return nil
		})
	}()

	raised, err := c.RaiseBlocker(ctx, dispatchyard.RaiseBlockerInput{
		SessionID: s.ID, Question: "Deploy with password=hunter2-correct-horse?", Options: []string{"yes", "no"},
		HoldsUp: "the staging deploy", Level: dispatchyard.LevelC,
		Evidence: []dispatchyard.EvidenceInput{{SeenAt: time.Now().Add(-time.Minute).Truncate(time.Second),
			Text: "all tests pass", Source: "go test ./..."}},
	})
	if err != nil {
		t.Fatalf("RaiseBlocker: %v", err)
	}
	if strings.Contains(raised.Copy.Question, "hunter2") || !strings.Contains(raised.Copy.Question, "[masked:") {
		t.Errorf("the broker's copy %q does not mask the secret", raised.Copy.Question)
	}

	waited := make(chan error, 1)
	var got verify.Verified
	go func() {
		var err error
		got, err = c.WaitForAnswer(ctx, raised)
		waited <- err
	}()
	b.answer(t, raised.ID, "yes")
	if err := <-waited; err != nil {
		t.Fatalf("WaitForAnswer: %v", err)
	}
	if got.BlockerID != raised.ID || got.Option != "yes" || got.Level != "C" ||
		got.AnsweredBy != "ana@example.com" || got.KeyID != pub.ID {
		t.Errorf("verified answer %+v is not ana's yes to %s", got, raised.ID)
	}

	deadline := time.After(20 * time.Second)
	for {
		mu.Lock()
		var kinds []dispatchyard.EventKind
		for _, e := range events {
			kinds = append(kinds, e.Kind)
		}
		mu.Unlock()
		if len(kinds) >= 2 {
			if kinds[0] != dispatchyard.KindBlocker || kinds[len(kinds)-1] != dispatchyard.KindAnswer {
				t.Errorf("subscribed events %v, want the blocker first and the answer last", kinds)
			}
			break
		}
		select {
		case <-deadline:
			t.Fatalf("subscription saw %v, want a blocker and an answer event", kinds)
		case <-time.After(50 * time.Millisecond):
		}
	}
	stopSub()
	if err := <-subDone; !errors.Is(err, context.Canceled) {
		t.Errorf("Subscribe = %v, want context.Canceled", err)
	}
	mu.Lock()
	defer mu.Unlock()
	for i := 1; i < len(events); i++ {
		if events[i].Position <= events[i-1].Position {
			t.Errorf("events out of order: %d after %d", events[i].Position, events[i-1].Position)
		}
	}
}

// An agent that pins another key is never handed the broker's answer.
func TestIntegrationAnAnswerSignedByAKeyNotPinnedIsRefused(t *testing.T) {
	b := newRealBroker(t)
	other, err := answer.NewSigner(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	pub := other.PublicKey()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	c, err := dispatchyard.Connect(ctx, dispatchyard.Options{
		Endpoint:    dispatchyard.Socket(b.sock),
		TrustedKeys: []verify.Key{{ID: pub.ID, PublicKey: pub.Key}},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	s, err := c.Register(ctx, dispatchyard.RegisterInput{})
	if err != nil {
		t.Fatal(err)
	}
	raised, err := c.RaiseBlocker(ctx, dispatchyard.RaiseBlockerInput{
		SessionID: s.ID, Question: "Deploy?", Options: []string{"yes", "no"}, HoldsUp: "the deploy",
		Level: dispatchyard.LevelC,
		Evidence: []dispatchyard.EvidenceInput{{SeenAt: time.Now().Add(-time.Minute).Truncate(time.Second),
			Text: "all tests pass"}},
	})
	if err != nil {
		t.Fatalf("RaiseBlocker: %v", err)
	}
	b.answer(t, raised.ID, "yes")
	got, err := c.WaitForAnswer(ctx, raised)
	if !errors.Is(err, verify.ErrUnknownKey) || got != (verify.Verified{}) {
		t.Errorf("WaitForAnswer = %+v, %v; want nothing and ErrUnknownKey", got, err)
	}
}
