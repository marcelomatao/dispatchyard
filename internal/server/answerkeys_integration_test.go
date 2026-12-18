//go:build integration

package server

import (
	"context"
	"crypto/sha256"
	"io"
	"log/slog"
	"net/http"
	"path/filepath"
	"testing"

	blockeranswer "github.com/marcelomatao/dispatchyard/internal/blocker/answer"
	mcptransport "github.com/marcelomatao/dispatchyard/internal/transport/mcp"
)

// testAnswerSigner is a signer with a test-only key.
func testAnswerSigner(t *testing.T) *blockeranswer.Signer {
	t.Helper()
	seed := sha256.Sum256([]byte("dispatchyard server TEST ONLY answer key"))
	s, err := blockeranswer.NewSigner(seed[:])
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// fetchKeySet GETs the key set at url with client and returns the keys it
// publishes, failing the test unless it is one a client accepts.
func fetchKeySet(t *testing.T, client *http.Client, url string) []byte {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, blockeranswer.MaxKeySetSize+1))
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET %s: status %d: %s", url, resp.StatusCode, body)
	}
	if _, err := blockeranswer.ParseKeySet(body); err != nil {
		t.Fatalf("ParseKeySet: %v: %s", err, body)
	}
	return body
}

// wantKeySet is the key set that publishes signer's key alone.
func wantKeySet(t *testing.T, signer *blockeranswer.Signer) string {
	t.Helper()
	doc, err := blockeranswer.MarshalKeySet(signer.PublicKey())
	if err != nil {
		t.Fatal(err)
	}
	return string(doc)
}

// A cluster publishes the key it signs answers with on its HTTPS
// listener, to a client with no token.
func TestIntegrationClusterPublishesTheAnswerKeys(t *testing.T) {
	signer := testAnswerSigner(t)
	c := startClusterWith(t, AgentSessions{Signer: signer})
	if got := fetchKeySet(t, c.client, c.base+mcptransport.AnswerKeysPath); string(got) != wantKeySet(t, signer) {
		t.Errorf("key set %s, want %s", got, wantKeySet(t, signer))
	}
}

// A local broker publishes the key it signs answers with on its MCP
// socket.
func TestIntegrationLocalPublishesTheAnswerKeys(t *testing.T) {
	signer := testAnswerSigner(t)
	sock := filepath.Join(t.TempDir(), "run", "mcp.sock")
	ctx, cancel := context.WithCancel(t.Context())
	ready := make(chan Addrs, 1)
	result := make(chan error, 1)
	go func() {
		result <- Run(ctx, Config{
			GRPCAddr: "127.0.0.1:0", HTTPAddr: "127.0.0.1:0", MCPSocketPath: sock,
			Authenticator: refuseAll{}, Version: "test", Logger: slog.New(slog.DiscardHandler),
			Sessions: AgentSessions{Signer: signer},
			Ready:    func(a Addrs) { ready <- a },
		})
	}()
	select {
	case <-ready:
	case err := <-result:
		t.Fatalf("Run returned before ready: %v", err)
	}
	t.Cleanup(func() {
		cancel()
		if err := <-result; err != nil {
			t.Errorf("Run: %v", err)
		}
	})
	client := unixClient(sock)
	t.Cleanup(client.CloseIdleConnections)
	if got := fetchKeySet(t, client, "http://localhost"+mcptransport.AnswerKeysPath); string(got) != wantKeySet(t, signer) {
		t.Errorf("key set %s, want %s", got, wantKeySet(t, signer))
	}
}
