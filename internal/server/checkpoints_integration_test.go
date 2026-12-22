//go:build integration

package server

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/checkpoint"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/eventlog/storetest"
	"github.com/marcelomatao/dispatchyard/internal/observe"
	"github.com/marcelomatao/dispatchyard/internal/store/memory"
	mcptransport "github.com/marcelomatao/dispatchyard/internal/transport/mcp"
	"github.com/marcelomatao/dispatchyard/internal/verify"
)

// testCheckpointSigner returns a signer with a new key, and a verifier that
// trusts it.
func testCheckpointSigner(t *testing.T) (*checkpoint.Signer, *checkpoint.Verifier) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	s, err := checkpoint.NewSigner("test-checkpoints", priv)
	if err != nil {
		t.Fatal(err)
	}
	v, err := checkpoint.NewVerifier(map[string]ed25519.PublicKey{"test-checkpoints": pub})
	if err != nil {
		t.Fatal(err)
	}
	return s, v
}

// appendTestEvents appends n events to customer's log.
func appendTestEvents(t *testing.T, store eventlog.Store, customer eventlog.CustomerID, n int) {
	t.Helper()
	head, err := store.Head(t.Context(), customer)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Append(t.Context(), head, storetest.Events(customer, head, n)); err != nil {
		t.Fatal(err)
	}
}

// checkpointSeqs returns the seqs of customer's checkpoints in cps.
func checkpointSeqs(t *testing.T, cps interface {
	List(context.Context, eventlog.CustomerID) ([]checkpoint.Checkpoint, error)
}, customer eventlog.CustomerID) string {
	t.Helper()
	list, err := cps.List(t.Context(), customer)
	if err != nil {
		t.Fatal(err)
	}
	seqs := make([]uint64, len(list))
	for i, c := range list {
		seqs[i] = c.Anchor.Seq
	}
	return fmt.Sprint(seqs)
}

// tickTwice sends two ticks: the second send returns once the first tick's
// checkpoints are taken.
func tickTwice(ticks chan<- time.Time) {
	ticks <- time.Time{}
	ticks <- time.Time{}
}

// A local server checkpoints its log as the policy says, counts each
// checkpoint on its metrics page, and takes a last one when it stops; the
// log then verifies against them.
func TestIntegrationLocalTakesCheckpoints(t *testing.T) {
	store, cps := memory.New(), checkpoint.NewMemoryStore()
	signer, verifier := testCheckpointSigner(t)
	ticks := make(chan time.Time)
	logged := &syncBuffer{}
	ctx, cancel := context.WithCancel(t.Context())
	ready := make(chan Addrs, 1)
	result := make(chan error, 1)
	go func() {
		result <- Run(ctx, Config{
			GRPCAddr: "127.0.0.1:0", HTTPAddr: "127.0.0.1:0", MetricsAddr: "127.0.0.1:0",
			Authenticator: aViewer, Version: "test", Sessions: AgentSessions{Store: store},
			Checkpoints: Checkpoints{
				Signer: signer, Store: cps, Policy: checkpoint.Policy{Every: 3}, Ticks: ticks,
			},
			Logger: observe.NewLogger(logged, nil),
			Ready:  func(a Addrs) { ready <- a },
		})
	}()
	var addrs Addrs
	select {
	case addrs = <-ready:
	case err := <-result:
		t.Fatalf("Run returned before ready: %v", err)
	}
	local := mcptransport.LocalCustomer

	appendTestEvents(t, store, local, 2)
	tickTwice(ticks) // the first events: the first checkpoint
	appendTestEvents(t, store, local, 2)
	tickTwice(ticks) // two short of three since: none
	if got := checkpointSeqs(t, cps, local); got != "[2]" {
		t.Errorf("checkpoints at %s while running, want [2]", got)
	}
	if code, page := fetch(t, "http://"+addrs.Metrics+"/metrics", nil); code != 200 ||
		!strings.Contains(page, "dispatchyard_checkpoints_total 1\n") ||
		!strings.Contains(page, "dispatchyard_checkpoint_errors_total 0\n") {
		t.Errorf("metrics page: %d, want one checkpoint taken and none failed:\n%s", code, page)
	}

	cancel()
	if err := <-result; err != nil {
		t.Fatalf("Run: %v", err)
	}
	if got := checkpointSeqs(t, cps, local); got != "[2 4]" {
		t.Errorf("checkpoints at %s after a clean stop, want the last at seq 4: [2 4]", got)
	}
	if _, err := verify.Log(t.Context(), store, local, verify.Options{Checkpoints: cps, Verifier: verifier}); err != nil {
		t.Errorf("verify against the checkpoints: %v", err)
	}
	if !strings.Contains(logged.String(), `"key_id":"test-checkpoints"`) {
		t.Errorf("the start does not name the checkpoint key:\n%s", logged.String())
	}
}

// A checkpoint that cannot be written is logged and counted, and the
// server goes on serving.
func TestIntegrationLocalCheckpointErrorsDoNotStopTheServer(t *testing.T) {
	store := memory.New()
	signer, _ := testCheckpointSigner(t)
	ticks := make(chan time.Time)
	logged := &syncBuffer{}
	ctx, cancel := context.WithCancel(t.Context())
	ready := make(chan Addrs, 1)
	result := make(chan error, 1)
	go func() {
		result <- Run(ctx, Config{
			GRPCAddr: "127.0.0.1:0", HTTPAddr: "127.0.0.1:0", MetricsAddr: "127.0.0.1:0",
			Authenticator: aViewer, Version: "test", Sessions: AgentSessions{Store: store},
			Checkpoints: Checkpoints{
				Signer: signer, Store: refusingCheckpoints{checkpoint.NewMemoryStore()},
				Policy: checkpoint.Policy{Every: 1}, Ticks: ticks,
			},
			Logger: observe.NewLogger(logged, nil),
			Ready:  func(a Addrs) { ready <- a },
		})
	}()
	var addrs Addrs
	select {
	case addrs = <-ready:
	case err := <-result:
		t.Fatalf("Run returned before ready: %v", err)
	}
	appendTestEvents(t, store, mcptransport.LocalCustomer, 1)
	tickTwice(ticks)
	// The first tick has failed; the second, still due, may have too.
	if code, page := fetch(t, "http://"+addrs.Metrics+"/metrics", nil); code != 200 ||
		!strings.Contains(page, "dispatchyard_checkpoint_errors_total 1\n") &&
			!strings.Contains(page, "dispatchyard_checkpoint_errors_total 2\n") {
		t.Errorf("metrics page: %d, want one or two checkpoints failed:\n%s", code, page)
	}
	cancel()
	if err := <-result; err != nil {
		t.Fatalf("Run: %v; a checkpoint error must not fail the server", err)
	}
	if !strings.Contains(logged.String(), "the checkpoint folder is read only") {
		t.Errorf("the error is not logged:\n%s", logged.String())
	}
}

// refusingCheckpoints is a checkpoint store that refuses every write.
type refusingCheckpoints struct{ *checkpoint.MemoryStore }

func (refusingCheckpoints) Append(context.Context, checkpoint.Checkpoint) error {
	return fmt.Errorf("the checkpoint folder is read only")
}

// A cluster server checkpoints each customer's log and takes a last one
// when it stops.
func TestIntegrationClusterTakesCheckpoints(t *testing.T) {
	store, cps := memory.New(), checkpoint.NewMemoryStore()
	signer, verifier := testCheckpointSigner(t)
	ticks := make(chan time.Time)
	c := startClusterWithCheckpoints(t, AgentSessions{Store: store}, Checkpoints{
		Signer: signer, Store: cps, Policy: checkpoint.Policy{Every: 10, Interval: time.Hour}, Ticks: ticks,
	})
	appendTestEvents(t, store, "acme", 3)
	tickTwice(ticks)
	appendTestEvents(t, store, "acme", 1)
	tickTwice(ticks)
	if got := checkpointSeqs(t, cps, "acme"); got != "[3]" {
		t.Errorf("checkpoints at %s while running, want [3]", got)
	}
	if err := c.stop(); err != nil {
		t.Fatalf("RunCluster: %v", err)
	}
	if got := checkpointSeqs(t, cps, "acme"); got != "[3 4]" {
		t.Errorf("checkpoints at %s after a clean stop, want [3 4]", got)
	}
	if _, err := verify.Log(t.Context(), store, "acme", verify.Options{Checkpoints: cps, Verifier: verifier}); err != nil {
		t.Errorf("verify against the checkpoints: %v", err)
	}
}
