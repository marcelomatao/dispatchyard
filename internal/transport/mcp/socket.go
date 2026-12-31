package mcptransport

import (
	"context"
	"log/slog"
	"net"
	"net/http"
	"os"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/marcelomatao/dispatchyard/internal/blocker/answer"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/identity/local"
)

// Path is where the MCP endpoint is served on the local socket.
const Path = "/mcp"

// SocketOptions configure NewSocketServer.
type SocketOptions struct {
	// Logger receives the SDK's log lines and every refused request. Nil
	// discards them.
	Logger *slog.Logger
	// Customer is the customer of every caller, LocalCustomer when empty.
	Customer eventlog.CustomerID
	// AnswerKeys are the public keys the broker signs answers with, served
	// at AnswerKeysPath with the same checks as Path. None serves nothing
	// there.
	AnswerKeys []answer.PublicKey
	// Routes are more handlers to serve on the socket, by their ServeMux
	// patterns, with the same checks as Path; they find the connection's
	// peer with SocketPeer.
	Routes map[string]http.Handler
	// Starter, when set, starts model calls' leases at LeaseStartPath,
	// with the same checks as Path, for the socket's caller.
	Starter Starter
	// Stepper, when set, runs steps sent to LeaseRunPath through runners.
	Stepper Stepper
	// Here, when set, starts at StartHerePath the leases on the broker's
	// own computer, in a runner's place.
	Here *HereOptions
}

type peerKey struct{}

// SocketPeer returns the peer of the socket connection r came over, a
// local.Peer, and false for a request that did not come over one.
func SocketPeer(r *http.Request) (net.Addr, bool) {
	p, ok := r.Context().Value(peerKey{}).(local.Peer)
	return p, ok
}

// NewSocketServer returns the HTTP server that serves the MCP server s,
// over streamable HTTP, on a Unix socket made with local.Listen. The
// listener already closes connections from other users; the server checks
// again that each request came over a connection from a process of the
// broker's own user, and that its Host names this machine, and refuses
// any other with 403. Only Path is served, AnswerKeysPath with answer
// keys, and opts.Routes. Shutting the server down closes the MCP sessions.
func NewSocketServer(s *mcp.Server, opts SocketOptions) *http.Server {
	log := opts.Logger
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	uid := uint32(os.Geteuid()) //nolint:gosec // a uid fits in 32 bits
	mcpHandler := newStreamableHandler(s, log, func(r *http.Request) (Caller, *AgentToken, bool) {
		// The handler below has checked the peer is the owner.
		peer, ok := r.Context().Value(peerKey{}).(local.Peer)
		return localCaller(opts.Customer, peer.UID), nil, ok
	})
	ownerOnly := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
			next.ServeHTTP(w, r)
		})
	}
	mux := http.NewServeMux()
	mux.Handle(Path, ownerOnly(mcpHandler))
	switch keys, err := answerKeysHandler(opts.AnswerKeys); {
	case err != nil:
		// Keys from a Signer always publish; this is a broken build.
		log.Error("mcp: the answer keys cannot be published", "err", err)
	case keys != nil:
		mux.Handle(AnswerKeysPath, ownerOnly(keys))
	}
	if opts.Here != nil {
		mux.Handle("POST "+StartHerePath, ownerOnly(startHereHandler(opts.Here, log, func(r *http.Request) (Caller, bool) {
			peer, ok := r.Context().Value(peerKey{}).(local.Peer)
			return localCaller(opts.Customer, peer.UID), ok
		})))
	}
	if opts.Starter != nil {
		holds := holdsMachine(opts.Stepper != nil)
		if opts.Here != nil {
			holds = HoldsHere
		}
		mux.Handle("POST "+LeaseStartPath, ownerOnly(leaseStartHandler(opts.Starter, holds, log, func(r *http.Request) (Caller, bool) {
			peer, ok := r.Context().Value(peerKey{}).(local.Peer)
			return localCaller(opts.Customer, peer.UID), ok
		})))
	}
	if opts.Stepper != nil {
		mux.Handle("POST "+LeaseRunPath, ownerOnly(leaseRunHandler(opts.Stepper, log, func(r *http.Request) (Caller, bool) {
			peer, ok := r.Context().Value(peerKey{}).(local.Peer)
			return localCaller(opts.Customer, peer.UID), ok
		})))
	}
	for pattern, h := range opts.Routes {
		mux.Handle(pattern, ownerOnly(h))
	}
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
