package mcptransport

import (
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/marcelomatao/dispatchyard/internal/blocker/answer"
	"github.com/marcelomatao/dispatchyard/internal/identity/agent"
)

// HTTPSOptions configure NewHTTPSHandler.
type HTTPSOptions struct {
	// Logger receives the SDK's log lines and every refused request. Nil
	// discards them.
	Logger *slog.Logger
	// AnswerKeys are the public keys the broker signs answers with, served
	// to anyone at AnswerKeysPath on the resource's host. None serves
	// nothing there.
	AnswerKeys []answer.PublicKey
	// Starter, when set, starts model calls' leases at LeaseStartPath on
	// the resource's host, behind the guard, for the agent whose token it
	// checked.
	Starter Starter
	// Stepper, when set, runs steps sent to LeaseRunPath through runners,
	// behind the same checks.
	Stepper Stepper
}

// NewHTTPSHandler returns the MCP endpoint of cluster mode: the MCP
// server s over streamable HTTP at the path of the guard's resource URL,
// behind the guard, which admits only a registered agent's valid bearer
// token issued for that resource, and the guard's protected resource
// metadata at its well-known path, and the answer key set at
// AnswerKeysPath when there are keys to publish. Every request to either must name the
// resource's own host in its Host header, or it is refused with 403
// before its token is looked at, which stops DNS rebinding. Other paths
// get 404, so it can sit beside the board's pages on one listener.
//
// The resource URL must have a path: the root is the board's.
func NewHTTPSHandler(s *mcp.Server, g *agent.Guard, opts HTTPSOptions) (*HTTPSHandler, error) {
	meta := g.Metadata()
	u, err := url.Parse(meta.Resource())
	if err != nil {
		return nil, errors.New("mcptransport: the resource is not a URL")
	}
	path := u.EscapedPath()
	if path == "" || path == "/" {
		return nil, errors.New("mcptransport: the MCP resource URL has no path, " +
			"such as /mcp: the root is the board's")
	}
	// The path becomes a route; only plain segments, so that it is not
	// read as a pattern.
	if strings.ContainsAny(path, "{}%") || strings.HasSuffix(path, "/") {
		return nil, errors.New("mcptransport: the MCP resource URL's path must be plain " +
			"segments, such as /mcp")
	}
	log := opts.Logger
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	host := resourceHost(u)
	onlyHost := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if resourceHost(&url.URL{Scheme: "https", Host: r.Host}) != host {
				log.WarnContext(r.Context(), "mcp: refused a request whose Host is not the resource's")
				refuse(w, "the Host header must name the broker's MCP resource")
				return
			}
			next.ServeHTTP(w, r)
		})
	}
	mcpHandler := newStreamableHandler(s, log, httpsCall)
	mux := http.NewServeMux()
	mux.Handle(meta.Path(), onlyHost(meta))
	mux.Handle(path, onlyHost(g.Wrap(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// A wait for an answer streams for as long as the agent waits,
		// past the listener's write timeout; idle sessions close after
		// sessionTimeout.
		if err := http.NewResponseController(w).SetWriteDeadline(time.Time{}); err != nil &&
			!errors.Is(err, http.ErrNotSupported) {
			log.WarnContext(r.Context(), "mcp: lift the write deadline", "err", err)
		}
		mcpHandler.ServeHTTP(w, r)
	}))))
	paths := []string{path, meta.Path()}
	if opts.Starter != nil {
		mux.Handle("POST "+LeaseStartPath, onlyHost(g.Wrap(leaseStartHandler(opts.Starter, holdsMachine(opts.Stepper != nil), log,
			func(r *http.Request) (Caller, bool) {
				c, _, ok := httpsCall(r)
				return c, ok
			}))))
		paths = append(paths, LeaseStartPath)
	}
	if opts.Stepper != nil {
		mux.Handle("POST "+LeaseRunPath, onlyHost(g.Wrap(leaseRunHandler(opts.Stepper, log,
			func(r *http.Request) (Caller, bool) {
				c, _, ok := httpsCall(r)
				return c, ok
			}))))
		paths = append(paths, LeaseRunPath)
	}
	keys, err := answerKeysHandler(opts.AnswerKeys)
	if err != nil {
		return nil, fmt.Errorf("mcptransport: publish the answer keys: %w", err)
	}
	if keys != nil {
		mux.Handle(AnswerKeysPath, onlyHost(keys))
		paths = append(paths, AnswerKeysPath)
	}
	return &HTTPSHandler{mux: mux, paths: paths}, nil
}

// HTTPSHandler is the MCP endpoint of cluster mode, made by
// NewHTTPSHandler.
type HTTPSHandler struct {
	mux   *http.ServeMux
	paths []string
}

// ServeHTTP serves the endpoint and its metadata.
func (h *HTTPSHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) { h.mux.ServeHTTP(w, r) }

// Paths returns the paths the handler serves: the resource's, its
// metadata's, with answer keys AnswerKeysPath, and with a Starter
// LeaseStartPath.
func (h *HTTPSHandler) Paths() []string { return slices.Clone(h.paths) }

// resourceHost returns u's host in lower case with the https port, 443,
// dropped, so that a Host header with or without it compares equal.
func resourceHost(u *url.URL) string {
	host := strings.ToLower(u.Host)
	if h, port, err := net.SplitHostPort(host); err == nil && port == "443" {
		if strings.Contains(h, ":") {
			return "[" + h + "]"
		}
		return h
	}
	return host
}
