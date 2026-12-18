package dispatchyard

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/url"
	"os/exec"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"golang.org/x/oauth2"
)

// Endpoint is where a broker is and how to reach it. Each connection, the
// first and every reconnect, is made afresh from it.
type Endpoint struct {
	name      string
	transport func() (mcp.Transport, error)
}

// Stdio is a broker reached by starting command with args and speaking MCP
// on its stdin and stdout, such as Stdio("dispatchyard", "mcp", "--socket",
// path). The command is started again on each reconnect.
func Stdio(command string, args ...string) Endpoint {
	return Endpoint{name: "the command " + command, transport: func() (mcp.Transport, error) {
		// The command and its arguments are the agent's own configuration.
		cmd := exec.Command(command, args...) //nolint:gosec,noctx // the agent names its broker command; it lives as long as the connection
		return &mcp.CommandTransport{Command: cmd}, nil
	}}
}

// Socket is a local broker reached on its MCP socket at path, as given to
// `dispatchyard server --mcp-socket`. The broker serves only processes of
// its own user there.
func Socket(path string) Endpoint {
	hc := &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", path)
		},
	}}
	return Endpoint{name: "the socket " + path, transport: func() (mcp.Transport, error) {
		// The broker is on this machine: a socket that does not answer
		// means it stopped, and the client's own backoff reconnects.
		return &mcp.StreamableClientTransport{Endpoint: "http://localhost/mcp", HTTPClient: hc, MaxRetries: 1}, nil
	}}
}

// HTTPS is a broker in cluster mode at the MCP resource URL rawURL, such as
// https://broker.example.com/mcp, reached with the bearer tokens tokens
// gives (an OAuth 2.1 access token issued for that resource). base, when
// not nil, holds the transport to send through, such as one trusting a
// private CA; it is wrapped to add the token. Only https URLs are
// allowed, so a token is never sent in clear.
func HTTPS(rawURL string, tokens oauth2.TokenSource, base *http.Client) Endpoint {
	return Endpoint{name: rawURL, transport: func() (mcp.Transport, error) {
		u, err := url.Parse(rawURL)
		if err != nil || u.Scheme != "https" || u.Host == "" {
			return nil, errors.New("dispatchyard: the broker's URL must be https://host/path")
		}
		if tokens == nil {
			return nil, errors.New("dispatchyard: HTTPS needs a token source")
		}
		var rt http.RoundTripper
		if base != nil {
			rt = base.Transport
		}
		// No client timeout: a wait for an answer is a long poll.
		hc := &http.Client{Transport: &oauth2.Transport{Source: tokens, Base: rt}}
		return &mcp.StreamableClientTransport{Endpoint: rawURL, HTTPClient: hc}, nil
	}}
}

// TransportEndpoint is a broker reached over the MCP transports newTransport
// makes, one per connection: for another transport, or a test's.
func TransportEndpoint(name string, newTransport func() (mcp.Transport, error)) Endpoint {
	return Endpoint{name: name, transport: newTransport}
}
