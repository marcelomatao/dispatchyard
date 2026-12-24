// Package mcptransport serves the broker's MCP tools to agents, on the
// official MCP Go SDK. It is a thin adapter: it lists the tools with their
// published, versioned schemas (packages mcpv1 and mcpv2), checks every call's
// arguments against them, and hands the call to the domain. It never
// starts a command.
package mcptransport

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	mcpv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/mcp/v1"
	mcpv3 "github.com/marcelomatao/dispatchyard/api/dispatchyard/mcp/v3"
	"github.com/marcelomatao/dispatchyard/internal/blocker"
	"github.com/marcelomatao/dispatchyard/internal/blocker/answer"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/lease"
)

// serverName is the name the broker gives clients at initialization.
const serverName = "dispatchyard"

// ServerOptions configure NewServer.
type ServerOptions struct {
	// Version is the running binary's version, which clients see.
	Version string
	// Logger receives the SDK's log lines, and the details of tool calls
	// that failed on the broker's side. Nil discards them.
	Logger *slog.Logger
	// Log is the event log the tools record to and read from, each call in
	// its caller's customer. Nil runs without one: the tools that need it
	// answer that they are not available.
	Log eventlog.Store
	// Clock gives the time of every event the tools record. Nil means
	// time.Now.
	Clock func() time.Time
	// HeartbeatEvery and MissedBeats are how often agents are asked to
	// heartbeat and how many heartbeats a session may miss before it is due
	// to be marked stale; zero means agentsession's defaults.
	HeartbeatEvery time.Duration
	MissedBeats    int
	// Keys seal the blockers agents raise, with each customer's key. Nil
	// runs without them: raise_blocker answers that it is not available.
	Keys blocker.Keys
	// LeasePolicy is what request_lease's admission decides by. One with no
	// floors means lease.DefaultPolicy.
	LeasePolicy lease.Policy
	// Signer signs the answers recorded through the tools' answer service
	// with the broker's key. Nil records none; wait_for_answer still reads
	// the answers recorded elsewhere.
	Signer *answer.Signer
	// Raised, when set, is called with each new blocker raise_blocker
	// records, as blocker.Options.Raised says.
	Raised func(context.Context, blocker.Blocker)
	// SubscribeWait is how long a subscribe call that has caught up waits
	// for a new event before it returns with none; zero means 25 seconds.
	SubscribeWait time.Duration
	// AnswerWait is the longest a wait_for_answer call waits for an answer
	// before it returns "pending"; zero means 25 seconds.
	AnswerWait time.Duration
}

// NewServer returns the broker's MCP server with the phase 1 tools, each
// listed with its newest published schemas (mcpv3.Tools). Each
// call's arguments are checked against the tool's input schema before
// anything else, and its handler learns who calls from CallerOf; a tool
// whose behaviour is not built yet answers with a tool error that says so.
func NewServer(opts ServerOptions) (s *mcp.Server, err error) {
	tools, err := mcpv3.Tools()
	if err != nil {
		return nil, err
	}
	log := opts.Logger
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	s = mcp.NewServer(&mcp.Implementation{Name: serverName, Version: opts.Version}, &mcp.ServerOptions{
		Logger: log,
		// Only tools, and their list never changes while the server runs.
		Capabilities: &mcp.ServerCapabilities{Tools: &mcp.ToolCapabilities{}},
	})
	// The SDK panics on a schema it cannot use. The schemas are embedded
	// and tested, so this is a broken build, reported as an error.
	defer func() {
		if r := recover(); r != nil {
			s, err = nil, fmt.Errorf("mcptransport: register the tools: %v", r)
		}
	}()
	built := newToolSet(opts)
	for _, t := range tools {
		tool := &mcp.Tool{
			Name:         t.Name,
			Description:  t.Description,
			InputSchema:  t.Input,
			OutputSchema: t.Output,
		}
		if !built.add(s, tool) {
			mcp.AddTool(s, tool, notAvailable(t.Name))
		}
	}
	return s, nil
}

// notAvailable is the handler of a tool whose behaviour is not built yet.
func notAvailable(name string) mcp.ToolHandlerFor[map[string]json.RawMessage, any] {
	err := errors.New(name + " is not available yet in this version of the broker (schema " +
		mcpv1.Version + ")")
	return func(context.Context, *mcp.CallToolRequest, map[string]json.RawMessage) (*mcp.CallToolResult, any, error) {
		return nil, nil, err
	}
}
