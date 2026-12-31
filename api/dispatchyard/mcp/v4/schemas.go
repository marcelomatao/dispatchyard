// Package mcpv4 holds version 4 of the JSON schemas of the broker's MCP
// tools: only the schemas that changed since version 3, each in its own
// file with an $id of the form urn:dispatchyard:mcp:<tool>:<input|output>:v4.
// A tool whose schemas did not change keeps its newest earlier files.
//
// The broker lists each tool with its newest schemas (Tools). A version 4
// input schema accepts every earlier input, and a version 4 output schema
// accepts every earlier output, so an agent built against an earlier
// version works unchanged. request_lease's version 4 adds the optional
// task_class, level and can_wait to its input, and release's the optional
// outcome to its input, and that and review to its output for a caller that
// sent one.
//
// Like the earlier versions, a published schema never changes: the
// integration test TestIntegrationPublishedSchemasNeverChange checks this
// directory's schemas against testdata/published.golden.
package mcpv4

import (
	"embed"
	"encoding/json"
	"fmt"

	mcpv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/mcp/v1"
	mcpv3 "github.com/marcelomatao/dispatchyard/api/dispatchyard/mcp/v3"
)

// Version is the version of the schemas in this package.
const Version = "v4"

//go:embed *.json
var files embed.FS

// changed are the tools whose schemas this version changes.
var changed = []string{"request_lease", "release"}

// Changed returns the tools whose schemas version 4 changes, each with its
// earlier description and its version 4 schemas.
func Changed() ([]mcpv1.Tool, error) {
	v3, err := mcpv3.Tools()
	if err != nil {
		return nil, err
	}
	out := make([]mcpv1.Tool, 0, len(changed))
	for _, t := range v3 {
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
		return nil, fmt.Errorf("mcpv4: %d changed tools found in version 3, want %d", len(out), len(changed))
	}
	return out, nil
}

// Tools returns the tools the broker serves, in version 1's order, each with
// its newest schemas.
func Tools() ([]mcpv1.Tool, error) {
	tools, err := mcpv3.Tools()
	if err != nil {
		return nil, err
	}
	v4, err := Changed()
	if err != nil {
		return nil, err
	}
	for i, t := range tools {
		for _, c := range v4 {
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
		return nil, fmt.Errorf("mcpv4: %w", err)
	}
	if !json.Valid(b) {
		return nil, fmt.Errorf("mcpv4: %s is not JSON", name)
	}
	return b, nil
}
