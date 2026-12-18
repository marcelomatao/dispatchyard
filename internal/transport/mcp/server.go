// Package mcptransport serves the broker's MCP tools to agents, on the
// official MCP Go SDK. It is a thin adapter: it lists the tools with their
// published, versioned schemas (package mcpv1), checks every call's
// arguments against them, and hands the call to the domain. It never
// starts a command.
package mcptransport

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	mcpv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/mcp/v1"
)

// serverName is the name the broker gives clients at initialization.
const serverName = "dispatchyard"

// ServerOptions configure NewServer.
type ServerOptions struct {
	// Version is the running binary's version, which clients see.
	Version string
	// Logger receives the SDK's log lines. Nil discards them.
	Logger *slog.Logger
}

// NewServer returns the broker's MCP server with the phase 1 tools. Each
// call's arguments are checked against the tool's input schema before
// anything else; a tool whose behaviour is not built yet answers with a
// tool error that says so.
func NewServer(opts ServerOptions) (s *mcp.Server, err error) {
	tools, err := mcpv1.Tools()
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
	for _, t := range tools {
		mcp.AddTool(s, &mcp.Tool{
			Name:         t.Name,
			Description:  t.Description,
			InputSchema:  t.Input,
			OutputSchema: t.Output,
		}, notAvailable(t.Name))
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
