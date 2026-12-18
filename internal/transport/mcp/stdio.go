package mcptransport

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// StdioOptions configure ServeStdio.
type StdioOptions struct {
	// SocketPath is the broker's MCP socket, as the server's MCPSocketPath.
	SocketPath string
	// In and Out are the agent's end of the conversation: the process's
	// stdin and stdout. Nothing else is ever written to Out.
	In  io.ReadCloser
	Out io.WriteCloser
	// Version is the running binary's version, which the agent sees.
	Version string
	// Logger receives the SDK's log lines. Nil discards them. It must not
	// write to Out.
	Logger *slog.Logger
}

// ServeStdio is the MCP server an agent starts as a command and speaks to
// on its stdin and stdout. It holds no state and does no work of its own:
// it connects to the broker's MCP socket, which serves only the user it
// runs as, offers the agent the tools the broker lists, and passes each
// call to the broker and the broker's answer back unchanged, so the
// broker checks every call. It returns when the agent closes In, the
// broker ends the session, or ctx is done; it returns nil when the agent
// closed In.
func ServeStdio(ctx context.Context, opts StdioOptions) error {
	log := opts.Logger
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	broker, err := mcp.NewClient(&mcp.Implementation{Name: serverName + "-stdio", Version: opts.Version},
		&mcp.ClientOptions{Logger: log}).
		Connect(ctx, &mcp.StreamableClientTransport{
			Endpoint:   "http://localhost" + Path,
			HTTPClient: unixHTTPClient(opts.SocketPath),
			// The broker is on this machine: a socket that does not
			// answer means it stopped, and its sessions went with it.
			MaxRetries: 1,
		}, nil)
	if err != nil {
		return fmt.Errorf("no broker answers on the MCP socket %s: start one with "+
			"`dispatchyard server --mcp-socket %s`: %w", opts.SocketPath, opts.SocketPath, err)
	}
	// Closing the broker's session at the end is all that is left to do.
	defer func() { _ = broker.Close() }()

	s := mcp.NewServer(&mcp.Implementation{Name: serverName, Version: opts.Version}, &mcp.ServerOptions{
		Logger:       log,
		Capabilities: &mcp.ServerCapabilities{Tools: &mcp.ToolCapabilities{}},
	})
	for tool, err := range broker.Tools(ctx, nil) {
		if err != nil {
			return fmt.Errorf("list the broker's tools: %w", err)
		}
		s.AddTool(tool, forward(broker))
	}
	agent, err := s.Connect(ctx, &mcp.IOTransport{Reader: opts.In, Writer: opts.Out}, nil)
	if err != nil {
		return fmt.Errorf("serve on stdio: %w", err)
	}
	brokerGone := make(chan struct{})
	go func() {
		defer close(brokerGone)
		// The session's end is the event; its error says no more.
		_ = broker.Wait()
	}()
	agentGone := make(chan error, 1)
	go func() { agentGone <- agent.Wait() }()
	select {
	case err := <-agentGone:
		if errors.Is(err, io.EOF) {
			return nil
		}
		return err
	case <-brokerGone:
		err = errors.New("the broker ended the session")
	case <-ctx.Done():
		err = ctx.Err()
	}
	return errors.Join(err, closeIgnoringEOF(agent), <-agentGone)
}

// forward returns a handler that passes a call on to the broker and its
// answer back.
func forward(broker *mcp.ClientSession) mcp.ToolHandler {
	return func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return broker.CallTool(ctx, &mcp.CallToolParams{Name: req.Params.Name, Arguments: req.Params.Arguments})
	}
}

// closeIgnoringEOF closes the agent's session.
func closeIgnoringEOF(ss *mcp.ServerSession) error {
	if err := ss.Close(); err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	return nil
}

// unixHTTPClient returns an HTTP client whose every connection goes to the
// Unix socket at path, whatever the URL's host.
func unixHTTPClient(path string) *http.Client {
	return &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", path)
		},
	}}
}
