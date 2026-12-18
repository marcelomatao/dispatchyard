package dispatchyard

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/marcelomatao/dispatchyard/sdk/go/verify"
)

// Options configure Connect.
type Options struct {
	// Endpoint is where the broker is: Stdio, Socket or HTTPS.
	Endpoint Endpoint
	// TrustedKeys are the broker's answer-signing keys the agent trusts,
	// pinned in its configuration. At least one is required; an answer
	// signed by any other key is refused.
	TrustedKeys []verify.Key
	// Clock is the agent's clock, which answers are checked against. Nil
	// means time.Now.
	Clock func() time.Time
	// Logger receives the MCP SDK's log lines. Nil discards them.
	Logger *slog.Logger
	// Version is the agent's version, which the broker sees.
	Version string
}

// Client is an agent's connection to a broker. It is safe for concurrent
// use.
type Client struct {
	endpoint Endpoint
	keys     *verify.Keys
	clock    func() time.Time
	mcp      *mcp.Client

	mu     sync.Mutex // held while connecting, so one caller reconnects
	cs     *mcp.ClientSession
	closed bool
}

// Connect connects to the broker at opts.Endpoint.
func Connect(ctx context.Context, opts Options) (*Client, error) {
	if opts.Endpoint.transport == nil {
		return nil, errors.New("dispatchyard: Options.Endpoint is not set")
	}
	if len(opts.TrustedKeys) == 0 {
		return nil, errors.New("dispatchyard: no broker key is trusted: set Options.TrustedKeys")
	}
	keys, err := verify.NewKeys(opts.TrustedKeys...)
	if err != nil {
		return nil, err
	}
	c := &Client{endpoint: opts.Endpoint, keys: keys, clock: opts.Clock}
	if c.clock == nil {
		c.clock = time.Now
	}
	log := opts.Logger
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	c.mcp = mcp.NewClient(&mcp.Implementation{Name: "dispatchyard-sdk-go", Version: opts.Version},
		&mcp.ClientOptions{Logger: log, Capabilities: &mcp.ClientCapabilities{}})
	if c.cs, err = c.dial(ctx); err != nil {
		return nil, err
	}
	return c, nil
}

// Close ends the client's session with the broker.
func (c *Client) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.closed = true
	if c.cs == nil {
		return nil
	}
	cs := c.cs
	c.cs = nil
	return cs.Close()
}

// dial opens a new session over a new connection.
func (c *Client) dial(ctx context.Context) (*mcp.ClientSession, error) {
	t, err := c.endpoint.transport()
	if err != nil {
		return nil, err
	}
	cs, err := c.mcp.Connect(ctx, t, nil)
	if err != nil {
		return nil, fmt.Errorf("dispatchyard: connect to %s: %w", c.endpoint.name, err)
	}
	return cs, nil
}

// session returns the open session, reconnecting when the last one
// dropped.
func (c *Client) session(ctx context.Context) (*mcp.ClientSession, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return nil, ErrClosed
	}
	if c.cs == nil {
		cs, err := c.dial(ctx)
		if err != nil {
			return nil, err
		}
		c.cs = cs
	}
	return c.cs, nil
}

// drop forgets cs after its connection failed, so the next call reconnects.
func (c *Client) drop(cs *mcp.ClientSession) {
	c.mu.Lock()
	if c.cs == cs {
		c.cs = nil
	}
	c.mu.Unlock()
	// The connection is gone; closing frees what is left of it.
	_ = cs.Close()
}

// call calls tool with args and meta, and decodes its structured result
// into out. When the connection drops it returns ErrConnectionLost, and the
// next call reconnects.
func (c *Client) call(ctx context.Context, tool string, args any, meta mcp.Meta, out any) (*mcp.CallToolResult, error) {
	cs, err := c.session(ctx)
	if err != nil {
		return nil, err
	}
	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: args, Meta: meta})
	var wire *jsonrpc.Error
	switch {
	case err == nil:
		return res, decode(tool, res, out)
	case ctx.Err() != nil:
		return nil, ctx.Err()
	case errors.As(err, &wire):
		return nil, &ToolError{Tool: tool, Message: wire.Message}
	}
	c.drop(cs)
	return nil, fmt.Errorf("%s: %w: %w", tool, ErrConnectionLost, err)
}

// decode reads res, the result of a call of tool, into out.
func decode(tool string, res *mcp.CallToolResult, out any) error {
	if res.IsError {
		var msg []string
		for _, c := range res.Content {
			if t, ok := c.(*mcp.TextContent); ok {
				msg = append(msg, t.Text)
			}
		}
		return &ToolError{Tool: tool, Message: strings.Join(msg, " ")}
	}
	if out == nil {
		return nil
	}
	data, err := json.Marshal(res.StructuredContent)
	if err != nil || res.StructuredContent == nil || json.Unmarshal(data, out) != nil {
		return fmt.Errorf("%s: %w", tool, ErrProtocol)
	}
	return nil
}
