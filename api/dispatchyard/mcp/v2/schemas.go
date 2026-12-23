// Package mcpv2 holds version 2 of the JSON schemas of the broker's MCP
// tools: only the schemas that changed since version 1, each in its own
// file with an $id of the form urn:dispatchyard:mcp:<tool>:<input|output>:v2.
// A tool whose schemas did not change keeps its version 1 files, in package
// mcpv1.
//
// The broker lists each tool with its newest schemas (Tools). A version 2
// input schema accepts every version 1 input, and a version 2 output schema
// accepts every version 1 output, so an agent built against version 1 works
// unchanged. An agent asks for a tool's version 2 output in the call's
// arguments (wait_for_answer's output_version); without that it gets
// version 1 output.
//
// Like version 1, a published schema never changes: the integration test
// TestIntegrationPublishedSchemasNeverChange checks this directory's
// schemas against testdata/published.golden.
package mcpv2

import (
	"embed"
	"encoding/json"
	"fmt"

	mcpv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/mcp/v1"
)

// Version is the version of the schemas in this package.
const Version = "v2"

//go:embed *.json
var files embed.FS

// changed are the tools whose schemas this version changes. Their schemas
// are in <name>.input.json and <name>.output.json.
var changed = []string{"wait_for_answer", "release", "request_lease", "subscribe"}

// Changed returns the tools whose schemas version 2 changes, each with its
// version 1 description and its version 2 schemas.
func Changed() ([]mcpv1.Tool, error) {
	v1, err := mcpv1.Tools()
	if err != nil {
		return nil, err
	}
	out := make([]mcpv1.Tool, 0, len(changed))
	for _, t := range v1 {
		for _, name := range changed {
			if t.Name != name {
				continue
			}
			if t.Input, err = read(name + ".input.json"); err != nil {
				return nil, err
			}
			if t.Output, err = read(name + ".output.json"); err != nil {
				return nil, err
			}
			out = append(out, t)
		}
	}
	if len(out) != len(changed) {
		return nil, fmt.Errorf("mcpv2: %d changed tools found in version 1, want %d", len(out), len(changed))
	}
	return out, nil
}

// Tools returns the tools the broker serves, in version 1's order, each with
// its newest schemas: version 2's where it changed them, version 1's
// otherwise.
func Tools() ([]mcpv1.Tool, error) {
	v1, err := mcpv1.Tools()
	if err != nil {
		return nil, err
	}
	v2, err := Changed()
	if err != nil {
		return nil, err
	}
	for i, t := range v1 {
		for _, c := range v2 {
			if c.Name == t.Name {
				v1[i] = c
			}
		}
	}
	return v1, nil
}

// read returns the schema in the named file, checked to be JSON.
func read(name string) (json.RawMessage, error) {
	b, err := files.ReadFile(name)
	if err != nil {
		return nil, fmt.Errorf("mcpv2: %w", err)
	}
	if !json.Valid(b) {
		return nil, fmt.Errorf("mcpv2: %s is not JSON", name)
	}
	return b, nil
}
