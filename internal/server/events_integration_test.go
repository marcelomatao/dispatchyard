//go:build integration

package server

import (
	"bufio"
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/agentsession"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/store/memory"
	grpctransport "github.com/marcelomatao/dispatchyard/internal/transport/grpc"
	mcptransport "github.com/marcelomatao/dispatchyard/internal/transport/mcp"
)

// streamOpened is the start of an event stream: the status, the content
// type and, for a stream, the id of its first message, the cursor where
// it starts.
type streamOpened struct {
	status      int
	contentType string
	cursor      string
}

// openEvents requests the event stream at url with client, sending
// authorization when set, and reads its start. The stream is left open
// until the caller closes it: not even the test's end closes it, so a
// test can stop the server with it open.
func openEvents(t *testing.T, client *http.Client, url, authorization string) (streamOpened, io.Closer) {
	t.Helper()
	req, err := http.NewRequestWithContext(context.WithoutCancel(t.Context()), http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	if authorization != "" {
		req.Header.Set("Authorization", authorization)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	got := streamOpened{status: resp.StatusCode, contentType: resp.Header.Get("Content-Type")}
	if resp.StatusCode == http.StatusOK {
		sc := bufio.NewScanner(resp.Body)
		for sc.Scan() && sc.Text() != "" {
			if id, ok := strings.CutPrefix(sc.Text(), "id: "); ok {
				got.cursor = id
			}
		}
	}
	return got, resp.Body
}

// startLocalEvents runs a local-mode server for this process's user with
// store as its log and an MCP socket in a temp dir, and returns the
// socket's path.
func startLocalEvents(t *testing.T, auth grpctransport.Authenticator, store eventlog.Store) string {
	t.Helper()
	sock := filepath.Join(t.TempDir(), "run", "mcp.sock")
	ctx, cancel := context.WithCancel(t.Context())
	ready := make(chan Addrs, 1)
	result := make(chan error, 1)
	go func() {
		result <- Run(ctx, Config{
			GRPCAddr: "127.0.0.1:0", HTTPAddr: "127.0.0.1:0", MCPSocketPath: sock,
			Authenticator: auth, Version: "test", Sessions: AgentSessions{Store: store},
			Logger: slog.New(slog.DiscardHandler),
			Ready:  func(a Addrs) { ready <- a },
		})
	}()
	select {
	case <-ready:
	case err := <-result:
		t.Fatalf("Run returned before ready: %v", err)
	}
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-result:
			if err != nil {
				t.Errorf("Run: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Error("Run did not stop with an event stream open")
		}
	})
	return sock
}

// In local mode the event stream is served on the MCP socket to its
// owner, signed in by the admin API's authenticator, for the local
// customer alone; a stream left open does not hold up the stop.
func TestIntegrationLocalServesTheEventStream(t *testing.T) {
	// Registered first, so it runs after the server stops.
	var open io.Closer
	t.Cleanup(func() {
		if open != nil {
			_ = open.Close()
		}
	})
	store := memory.New()
	agentsessionRegistered(t, store, mcptransport.LocalCustomer)
	sock := startLocalEvents(t, ownerAuth(), store)
	client := unixClient(sock)
	t.Cleanup(client.CloseIdleConnections)

	got, body := openEvents(t, client, "http://localhost/events/v1", "")
	open = body
	if got.status != http.StatusOK || got.contentType != "text/event-stream" || got.cursor != "local:1" {
		t.Errorf("the owner's stream started %+v, want 200, an event stream, at local:1", got)
	}
	for query, want := range map[string]int{"?customer=acme": http.StatusForbidden, "?kind=machine": http.StatusBadRequest} {
		got, body := openEvents(t, client, "http://localhost/events/v1"+query, "")
		_ = body.Close()
		if got.status != want {
			t.Errorf("%s: %d, want %d", query, got.status, want)
		}
	}
}

// The local socket's stream signs its callers in with the admin API's
// authenticator, not the socket's own owner check alone.
func TestIntegrationLocalEventStreamNeedsTheAuthenticator(t *testing.T) {
	sock := startLocalEvents(t, refuseAll{}, memory.New())
	client := unixClient(sock)
	t.Cleanup(client.CloseIdleConnections)
	got, body := openEvents(t, client, "http://localhost/events/v1", "")
	_ = body.Close()
	if got.status != http.StatusUnauthorized {
		t.Errorf("a caller the authenticator refuses: %d, want 401", got.status)
	}
}

// In cluster mode the event stream is served on the HTTPS listener to the
// bearers of ID tokens the admin API takes, for the customers the broker
// knows.
func TestIntegrationClusterServesTheEventStream(t *testing.T) {
	store := memory.New()
	agentsessionRegistered(t, store, "acme")
	c := startClusterWith(t, AgentSessions{Store: store, Keys: testKeys(t)})
	viewer := c.idToken(t, []string{"dy-viewers"}, nil)
	nobody := c.idToken(t, []string{"dy-strangers"}, nil)
	admin := c.idToken(t, []string{"dy-admins"}, nil)
	t.Cleanup(c.client.CloseIdleConnections)

	for _, tc := range []struct {
		query, token string
		want         int
	}{
		{"?customer=acme", "", http.StatusUnauthorized},
		{"?customer=acme", nobody, http.StatusForbidden},
		{"?customer=globex", viewer, http.StatusForbidden},
		{"?customer=acme", viewer, http.StatusOK},
	} {
		authorization := ""
		if tc.token != "" {
			authorization = "Bearer " + tc.token
		}
		got, body := openEvents(t, c.client, c.base+"/events/v1"+tc.query, authorization)
		_ = body.Close()
		if got.status != tc.want {
			t.Errorf("%s with token %v: %d, want %d", tc.query, tc.token != "", got.status, tc.want)
		}
		if got.status == http.StatusOK && (got.contentType != "text/event-stream" || got.cursor != "acme:1") {
			t.Errorf("%s: the stream started %+v, want an event stream at acme:1", tc.query, got)
		}
	}

	// A customer the broker learns of may be followed from then on.
	if got := c.call(t, "POST", "/v1/customers", admin, `{"customer_id": "globex"}`); got != http.StatusOK {
		t.Fatalf("creating globex: %d", got)
	}
	got, body := openEvents(t, c.client, c.base+"/events/v1?customer=globex&kind=blocker", "Bearer "+viewer)
	_ = body.Close()
	if got.status != http.StatusOK {
		t.Errorf("globex once created: %d, want 200", got.status)
	}
}

// agentsessionRegistered appends one agent's registration to c's log.
func agentsessionRegistered(t *testing.T, store eventlog.Store, c eventlog.CustomerID) {
	t.Helper()
	head, err := store.Head(t.Context(), c)
	if err != nil {
		t.Fatal(err)
	}
	e := eventlog.Event{
		ID: "registered-" + string(c), Source: "/test", Type: agentsession.TypeRegistered, Subject: "s1",
		Time: time.Now().UTC(), DataContentType: "application/json", Data: []byte(`{"session_id":"s1"}`),
		Customer: c, Actor: "agent:bot", SchemaVersion: 1,
	}
	if err := store.Append(t.Context(), head, []eventlog.Event{e.Seal(head)}); err != nil {
		t.Fatal(err)
	}
}

// In cluster mode the board's live route is a page route: it sends a
// stranger to sign in, and a bearer token, which the event stream takes,
// does not open it.
func TestIntegrationClusterServesTheBoardsLiveRoute(t *testing.T) {
	c := startClusterWith(t, AgentSessions{Store: memory.New(), Keys: testKeys(t)})
	viewer := c.idToken(t, []string{"dy-viewers"}, nil)
	t.Cleanup(c.client.CloseIdleConnections)
	const live = "/board/live?customer=acme&view=blockers"
	for _, authorization := range []string{"", "Bearer " + viewer} {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, c.base+live, nil)
		if err != nil {
			t.Fatal(err)
		}
		if authorization != "" {
			req.Header.Set("Authorization", authorization)
		}
		resp, err := c.client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if want := "/auth/login?return=" + url.QueryEscape(live); resp.StatusCode != http.StatusSeeOther ||
			resp.Header.Get("Location") != want {
			t.Errorf("GET %s with a bearer %v = %d to %q, want 303 to sign in", live, authorization != "",
				resp.StatusCode, resp.Header.Get("Location"))
		}
	}
}
