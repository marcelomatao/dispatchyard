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
	// Backoff paces reconnecting. Zero values mean its defaults.
	Backoff Backoff
	// Logger receives the MCP SDK's log lines. Nil discards them.
	Logger *slog.Logger
	// Version is the agent's version, which the broker sees.
	Version string
}

// Backoff paces reconnecting after a dropped connection: the first wait is
// Initial, each next one doubles, up to Max, until a connection opens or the
// call's context ends.
type Backoff struct {
	Initial time.Duration // default 100ms
	Max     time.Duration // default 10s
}

// Client is an agent's connection to a broker. It is safe for concurrent
// use.
type Client struct {
	endpoint Endpoint
	keys     *verify.Keys
	clock    func() time.Time
	backoff  Backoff
	mcp      *mcp.Client
	progress *progressRouter
	// sleep waits d, or until ctx ends or the client is closed; tests
	// replace it.
	sleep func(ctx context.Context, d time.Duration) error
	// done is closed by Close, which stops a reconnect.
	done      chan struct{}
	closeOnce sync.Once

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
	c := &Client{endpoint: opts.Endpoint, keys: keys, clock: opts.Clock, backoff: opts.Backoff,
		progress: newProgressRouter(), done: make(chan struct{})}
	c.sleep = c.sleepCtx
	if c.clock == nil {
		c.clock = time.Now
	}
	if c.backoff.Initial <= 0 {
		c.backoff.Initial = 100 * time.Millisecond
	}
	if c.backoff.Max < c.backoff.Initial {
		c.backoff.Max = max(10*time.Second, c.backoff.Initial)
	}
	log := opts.Logger
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	c.mcp = mcp.NewClient(&mcp.Implementation{Name: "dispatchyard-sdk-go", Version: opts.Version},
		&mcp.ClientOptions{Logger: log, Capabilities: &mcp.ClientCapabilities{},
			ProgressNotificationHandler: c.progress.handle})
	if c.cs, err = c.dial(ctx); err != nil {
		return nil, err
	}
	return c, nil
}

// Close ends the client's session with the broker.
func (c *Client) Close() error {
	c.closeOnce.Do(func() { close(c.done) })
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

// session returns the open session, reconnecting with backoff when the last
// one dropped.
func (c *Client) session(ctx context.Context) (*mcp.ClientSession, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return nil, ErrClosed
	}
	wait := c.backoff.Initial
	for c.cs == nil {
		cs, err := c.dial(ctx)
		if err == nil {
			c.cs = cs
			break
		}
		if err := c.sleep(ctx, wait); err != nil {
			return nil, err
		}
		select {
		case <-c.done:
			return nil, ErrClosed
		default:
		}
		wait = min(2*wait, c.backoff.Max)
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
// into out. When the connection drops, a call that is safe to repeat is
// made again on a new connection; any other returns ErrConnectionLost.
func (c *Client) call(ctx context.Context, tool string, args any, meta mcp.Meta, repeat bool,
	out any) (*mcp.CallToolResult, error) {
	for {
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
		if !repeat {
			return nil, fmt.Errorf("%s: %w: %w", tool, ErrConnectionLost, err)
		}
	}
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

func (c *Client) sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-c.done:
		return ErrClosed
	case <-t.C:
		return nil
	}
}
