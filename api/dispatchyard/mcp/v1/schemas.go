// Package mcpv1 holds version 1 of the JSON schemas of the broker's MCP
// tools: for each tool, the schema of its input and of its structured
// output. They are JSON Schema draft 2020-12 files kept next to this file,
// each with an $id of the form urn:dispatchyard:mcp:<tool>:<input|output>:v1.
//
// A published schema never changes. A change is a new version in a new
// directory (v2, and so on) with a new $id; the integration test
// TestIntegrationPublishedSchemasNeverChange fails for a schema changed in
// place.
package mcpv1

import (
	"embed"
	"encoding/json"
	"fmt"
)

// Version is the version of the schemas in this package.
const Version = "v1"

//go:embed *.json
var files embed.FS

// Tool is one MCP tool: its name, what it does, and its schemas.
type Tool struct {
	Name        string
	Description string
	// Input and Output are the JSON schemas of the tool's arguments and of
	// its structured result.
	Input, Output json.RawMessage
}

// tools are the tools, with their descriptions. Their schemas are in <name>.input.json and
// <name>.output.json.
var tools = []struct{ name, description string }{
	{"register", "Start a session for this agent. Call it once at start, " +
		"then call heartbeat as often as the result says."},
	{"heartbeat", "Keep this agent's session alive. A session without " +
		"heartbeats is marked stale and shown so on the board."},
	{"raise_blocker", "Raise a blocker: a question the agent cannot answer " +
		"itself, with what it holds up, the evidence and when it was seen, " +
		"the level that may answer (A to D) and a deadline."},
	{"wait_for_answer", "Wait for the signed answer to a blocker this agent " +
		"raised. The answer is pushed when it comes, and survives a reconnect."},
	{"answer", "Answer a blocker as a manager agent, only within the level " +
		"and scope an admin delegated to this agent."},
	{"subscribe", "Receive the broker's events of the given kinds, within " +
		"this agent's own customer."},
	{"request_lease", "Ask for room on a machine or a model account for " +
		"one step, before starting it. The lease may wait in the queue; call " +
		"release when the step ends."},
	{"release", "Hand back a lease's room when its step ends, with what " +
		"it used if known, or give up a lease that has not started."},
}

// Tools returns the tools, each with its schemas.
func Tools() ([]Tool, error) {
	out := make([]Tool, 0, len(tools))
	for _, t := range tools {
		in, err := read(t.name + ".input.json")
		if err != nil {
			return nil, err
		}
		res, err := read(t.name + ".output.json")
		if err != nil {
			return nil, err
		}
		out = append(out, Tool{Name: t.name, Description: t.description, Input: in, Output: res})
	}
	return out, nil
}

// read returns the schema in the named file, checked to be JSON.
func read(name string) (json.RawMessage, error) {
	b, err := files.ReadFile(name)
	if err != nil {
		return nil, fmt.Errorf("mcpv1: %w", err)
	}
	if !json.Valid(b) {
		return nil, fmt.Errorf("mcpv1: %s is not JSON", name)
	}
	return b, nil
}
