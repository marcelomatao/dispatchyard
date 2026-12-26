// Package mcpv3 holds version 3 of the JSON schemas of the broker's MCP
// tools: only the schemas that changed since version 2, each in its own
// file with an $id of the form urn:dispatchyard:mcp:<tool>:<input|output>:v3.
// A tool whose schemas did not change keeps its newest earlier files.
//
// The broker lists each tool with its newest schemas (Tools). A version 3
// input schema accepts every version 2 input, and a version 3 output schema
// accepts every version 2 output, so an agent built against an earlier
// version works unchanged. An agent asks for request_lease's version 3
// output, which adds the lease's start token, with output_version "v3".
// raise_blocker's version 3 adds the optional kind and repo to its input.
//
// Like the earlier versions, a published schema never changes: the
// integration test TestIntegrationPublishedSchemasNeverChange checks this
// directory's schemas against testdata/published.golden.
package mcpv3

import (
	"embed"
	"encoding/json"
	"fmt"

	mcpv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/mcp/v1"
	mcpv2 "github.com/marcelomatao/dispatchyard/api/dispatchyard/mcp/v2"
)

// Version is the version of the schemas in this package.
const Version = "v3"

//go:embed *.json
var files embed.FS

// changed are the tools whose schemas this version changes.
var changed = []string{"request_lease", "raise_blocker"}

// Changed returns the tools whose schemas version 3 changes, each with its
// earlier description and its version 3 schemas.
func Changed() ([]mcpv1.Tool, error) {
	v2, err := mcpv2.Tools()
	if err != nil {
		return nil, err
	}
	out := make([]mcpv1.Tool, 0, len(changed))
	for _, t := range v2 {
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
		return nil, fmt.Errorf("mcpv3: %d changed tools found in version 2, want %d", len(out), len(changed))
	}
	return out, nil
}

// Tools returns the tools the broker serves, in version 1's order, each with
// its newest schemas.
func Tools() ([]mcpv1.Tool, error) {
	tools, err := mcpv2.Tools()
	if err != nil {
		return nil, err
	}
	v3, err := Changed()
	if err != nil {
		return nil, err
	}
	for i, t := range tools {
		for _, c := range v3 {
			if c.Name == t.Name {
				tools[i] = c
			}
		}
	}
	return tools, nil
}

// read returns the schema in the named file, checked to be JSON.
func read(name string) (json.RawMessage, error) {
	b, err := files.ReadFile(name)
	if err != nil {
		return nil, fmt.Errorf("mcpv3: %w", err)
	}
	if !json.Valid(b) {
		return nil, fmt.Errorf("mcpv3: %s is not JSON", name)
	}
	return b, nil
}
