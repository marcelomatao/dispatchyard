//go:build integration

package server

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/marcelomatao/dispatchyard/internal/blocker"
	"github.com/marcelomatao/dispatchyard/internal/sealing"
	"github.com/marcelomatao/dispatchyard/internal/store/memory"
	mcptransport "github.com/marcelomatao/dispatchyard/internal/transport/mcp"
)

// A local-mode server given keys serves raise_blocker: an agent on the MCP
// socket registers and raises a blocker, which lands in the local log
// sealed with those keys.
func TestIntegrationLocalServerRecordsABlocker(t *testing.T) {
	store := memory.New()
	master, err := sealing.GenerateMasterKey(filepath.Join(t.TempDir(), "master.key"))
	if err != nil {
		t.Fatal(err)
	}
	keys := sealing.NewKeyring(master, sealing.NewMemoryKeyStore())
	clock := &fakeClock{now: time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)}
	sock := filepath.Join(t.TempDir(), "run", "mcp.sock")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	ready, result := make(chan Addrs, 1), make(chan error, 1)
	go func() {
		result <- Run(ctx, Config{
			GRPCAddr: "127.0.0.1:0", HTTPAddr: "127.0.0.1:0", MCPSocketPath: sock,
			Authenticator: refuseAll{}, Version: "test",
			Logger:   slog.New(slog.NewJSONHandler(io.Discard, nil)),
			Sessions: AgentSessions{Store: store, Clock: clock.Now, Keys: keys},
			Ready:    func(a Addrs) { ready <- a },
		})
	}()
	select {
	case <-ready:
	case err := <-result:
		t.Fatalf("Run returned before ready: %v", err)
	}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test-agent", Version: "test"}, nil).
		Connect(t.Context(), &mcp.StreamableClientTransport{
			Endpoint: "http://localhost/mcp", HTTPClient: unixClient(sock),
		}, nil)
	if err != nil {
		t.Fatal(err)
	}
	id := registerOver(t, cs)
	res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "raise_blocker", Arguments: map[string]any{
		"session_id": id, "question": "Ship the release?", "holds_up": "the release", "level": "D",
	}})
	if err != nil || res.IsError {
		t.Fatalf("raise_blocker = (%+v, %v)", res, err)
	}
	b, err := json.Marshal(res.StructuredContent)
	if err != nil {
		t.Fatal(err)
	}
	var out struct {
		BlockerID string `json:"blocker_id"`
	}
	if err := json.Unmarshal(b, &out); err != nil || out.BlockerID == "" {
		t.Fatalf("raise_blocker's result %s: %v", b, err)
	}
	e := waitForEvent(t, store, mcptransport.LocalCustomer, 2)
	if e.Type != blocker.RaisedType || e.Subject != out.BlockerID {
		t.Fatalf("event 2: %s of %s, want the blocker %s", e.Type, e.Subject, out.BlockerID)
	}
	got, err := blocker.Open(t.Context(), keys, mcptransport.LocalCustomer, e)
	if err != nil || got.Question != "Ship the release?" {
		t.Errorf("read back %+v, %v", got, err)
	}
	_ = cs.Close()
	cancel()
	if err := <-result; err != nil {
		t.Errorf("Run: %v", err)
	}
}
