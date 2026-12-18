package mcptransport

import (
	"context"
	"log/slog"
	"net"
	"net/http"
	"os"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/marcelomatao/dispatchyard/internal/identity/local"
)

// Path is where the MCP endpoint is served on the local socket.
const Path = "/mcp"

// SocketOptions configure NewSocketServer.
type SocketOptions struct {
	// Logger receives the SDK's log lines and every refused request. Nil
	// discards them.
	Logger *slog.Logger
}

type peerKey struct{}

// NewSocketServer returns the HTTP server that serves the MCP server s,
// over streamable HTTP, on a Unix socket made with local.Listen. The
// listener already closes connections from other users; the server checks
// again that each request came over a connection from a process of the
// broker's own user, and that its Host names this machine, and refuses
// any other with 403. Only Path is served. Shutting the server down closes
// the MCP sessions.
func NewSocketServer(s *mcp.Server, opts SocketOptions) *http.Server {
	log := opts.Logger
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	uid := uint32(os.Geteuid()) //nolint:gosec // a uid fits in 32 bits
	mcpHandler := newStreamableHandler(s, log, func(r *http.Request) (Caller, *AgentToken, bool) {
		// The handler below has checked the peer is the owner.
		peer, ok := r.Context().Value(peerKey{}).(local.Peer)
		return localCaller(peer.UID), nil, ok
	})
	mux := http.NewServeMux()
	mux.Handle(Path, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		peer, ok := r.Context().Value(peerKey{}).(local.Peer)
		switch {
		case !ok:
			log.WarnContext(r.Context(), "mcp: refused a request with no local peer")
			refuse(w, "not a connection over the broker's socket")
			return
		case peer.UID != uid:
			log.WarnContext(r.Context(), "mcp: refused a request from another user", "uid", peer.UID)
			refuse(w, "another user")
			return
		case !isLoopbackHost(r.Host):
			log.WarnContext(r.Context(), "mcp: refused a request whose Host is not this machine")
			refuse(w, "the Host header must name this machine, such as localhost")
			return
		}
		mcpHandler.ServeHTTP(w, r)
	}))
	srv := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: readHeaderTimeout,
		ReadTimeout:       readTimeout,
		// No write timeout: a wait for an answer streams for as long as
		// the agent waits. Idle sessions close after sessionTimeout.
		IdleTimeout:    idleTimeout,
		MaxHeaderBytes: maxHeaderBytes,
		ErrorLog:       slog.NewLogLogger(log.Handler(), slog.LevelWarn),
		ConnContext: func(ctx context.Context, c net.Conn) context.Context {
			if p, ok := local.PeerOf(c.RemoteAddr()); ok {
				return context.WithValue(ctx, peerKey{}, p)
			}
			return ctx
		},
	}
	srv.RegisterOnShutdown(func() { CloseSessions(s) })
	return srv
}
