package mcptransport

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/marcelomatao/dispatchyard/internal/identity/local"
)

// initialize is the body of an MCP initialize request.
const initialize = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{` +
	`"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"t","version":"1"}}}`

// post sends an initialize request to h with the given Host, over a
// connection whose peer is peer (none when nil).
func post(t *testing.T, h http.Handler, host string, peer *local.Peer) *httptest.ResponseRecorder {
	t.Helper()
	ctx := t.Context()
	if peer != nil {
		ctx = context.WithValue(ctx, peerKey{}, *peer)
	}
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "http://"+host+Path, strings.NewReader(initialize))
	req.Host = host
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func newSocketHandler(t *testing.T) http.Handler {
	t.Helper()
	s, err := NewServer(ServerOptions{Version: "test"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { CloseSessions(s) })
	return NewSocketServer(s, SocketOptions{}).Handler
}

// The socket serves only the owner's processes, with a loopback Host.
func TestSocketHandlerAdmitsTheOwner(t *testing.T) {
	h := newSocketHandler(t)
	me := local.Peer{UID: uint32(os.Geteuid()), PID: 1} //nolint:gosec // a uid fits in 32 bits
	for _, host := range []string{"localhost", "localhost:80", "127.0.0.1", "[::1]:8080", "LOCALHOST"} {
		if rec := post(t, h, host, &me); rec.Code != http.StatusOK {
			t.Errorf("Host %q: status %d, want 200: %s", host, rec.Code, rec.Body)
		}
	}
}

func TestSocketHandlerRefuses(t *testing.T) {
	h := newSocketHandler(t)
	me := local.Peer{UID: uint32(os.Geteuid()), PID: 1}        //nolint:gosec // a uid fits in 32 bits
	other := local.Peer{UID: uint32(os.Geteuid()) + 1, PID: 2} //nolint:gosec // a uid fits in 32 bits
	for name, c := range map[string]struct {
		host string
		peer *local.Peer
	}{
		"no peer, as on a listener with no peer check": {"localhost", nil},
		"another user's process":                       {"localhost", &other},
		"a foreign Host, as after DNS rebinding":       {"evil.example", &me},
		"a foreign Host that starts like localhost":    {"localhost.evil.example", &me},
		"an empty Host":                                {"", &me},
	} {
		t.Run(name, func(t *testing.T) {
			rec := post(t, h, c.host, c.peer)
			if rec.Code != http.StatusForbidden {
				t.Errorf("status %d, want 403: %s", rec.Code, rec.Body)
			}
		})
	}
}

// More routes are served on the socket behind the same checks, and see
// the connection's peer through SocketPeer.
func TestSocketServesMoreRoutesToTheOwner(t *testing.T) {
	s, err := NewServer(ServerOptions{Version: "test"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { CloseSessions(s) })
	extra := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		addr, ok := SocketPeer(r)
		if !ok {
			http.Error(w, "no peer", http.StatusInternalServerError)
			return
		}
		_, _ = w.Write([]byte(addr.String()))
	})
	h := NewSocketServer(s, SocketOptions{Routes: map[string]http.Handler{"GET /extra": extra}}).Handler
	me := local.Peer{UID: uint32(os.Geteuid()), PID: 7}        //nolint:gosec // a uid fits in 32 bits
	other := local.Peer{UID: uint32(os.Geteuid()) + 1, PID: 2} //nolint:gosec // a uid fits in 32 bits
	get := func(host string, peer *local.Peer) *httptest.ResponseRecorder {
		ctx := t.Context()
		if peer != nil {
			ctx = context.WithValue(ctx, peerKey{}, *peer)
		}
		req := httptest.NewRequestWithContext(ctx, http.MethodGet, "http://"+host+"/extra", nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	if rec := get("localhost", &me); rec.Code != http.StatusOK || rec.Body.String() != me.String() {
		t.Errorf("the owner: %d %q, want 200 and the peer", rec.Code, rec.Body)
	}
	for name, rec := range map[string]*httptest.ResponseRecorder{
		"no peer": get("localhost", nil), "another user": get("localhost", &other),
		"a foreign Host": get("evil.example", &me),
	} {
		if rec.Code != http.StatusForbidden {
			t.Errorf("%s: %d, want 403", name, rec.Code)
		}
	}
}
