package mcptransport

import (
	"log/slog"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// The HTTP limits of the MCP endpoint. Tool arguments are small: the
// largest, raise_blocker's, is bounded by its schema well under this.
const (
	maxBodyBytes      = 1 << 20
	maxHeaderBytes    = 64 << 10
	readHeaderTimeout = 5 * time.Second
	readTimeout       = 30 * time.Second
	idleTimeout       = 2 * time.Minute
	// sessionTimeout closes an MCP session that sends nothing for this long.
	sessionTimeout = 30 * time.Minute
)

// newStreamableHandler returns the SDK's streamable HTTP handler for s,
// whose tool calls see the caller callerOf finds for their request (see
// withCheckedCall). Its DNS rebinding protection, which refuses a request that
// reaches a loopback address with a Host that is not loopback, stays on:
// no option here turns it off.
func newStreamableHandler(s *mcp.Server, log *slog.Logger,
	checkedOf func(*http.Request) (Caller, *AgentToken, bool)) http.Handler {
	return withCheckedCall(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return s },
		&mcp.StreamableHTTPOptions{
			Logger:              log,
			SessionTimeout:      sessionTimeout,
			MaxRequestBodyBytes: maxBodyBytes,
		}), checkedOf)
}

// CloseSessions closes every session of s, such as the long-lived streams
// of agents waiting for an answer, so that an HTTP server shutting down
// does not wait for them. Register it with the server's RegisterOnShutdown.
func CloseSessions(s *mcp.Server) {
	for ss := range s.Sessions() {
		// The session is going either way; there is no one to tell.
		_ = ss.Close()
	}
}

// refuse answers 403 with a short reason that echoes nothing the client
// sent.
func refuse(w http.ResponseWriter, why string) {
	http.Error(w, "forbidden: "+why, http.StatusForbidden)
}

// isLoopbackHost reports whether host, a request's Host with or without a
// port, names this machine: localhost or a loopback IP address.
func isLoopbackHost(host string) bool {
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	} else {
		host = strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
