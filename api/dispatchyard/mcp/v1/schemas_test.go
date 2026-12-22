package mcpv1_test

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	mcpv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/mcp/v1"
)

// The phase 1 tools, and the lease tools of phase 2.
var wantTools = []string{"register", "heartbeat", "raise_blocker", "wait_for_answer", "answer", "subscribe",
	"request_lease", "release"}

func TestToolsAreTheTools(t *testing.T) {
	tools, err := mcpv1.Tools()
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tool := range tools {
		names = append(names, tool.Name)
		if tool.Description == "" {
			t.Errorf("%s has no description", tool.Name)
		}
	}
	if !slices.Equal(names, wantTools) {
		t.Errorf("tools %q, want %q", names, wantTools)
	}
}

// Each schema names its draft and an $id that says which tool, which side
// and which version it is, so a client can tell versions apart.
func TestSchemasCarryTheirVersion(t *testing.T) {
	tools, err := mcpv1.Tools()
	if err != nil {
		t.Fatal(err)
	}
	if mcpv1.Version != "v1" {
		t.Errorf("Version = %q, want v1", mcpv1.Version)
	}
	for _, tool := range tools {
		for side, raw := range map[string]json.RawMessage{"input": tool.Input, "output": tool.Output} {
			var head struct {
				Schema string `json:"$schema"`
				ID     string `json:"$id"`
				Type   string `json:"type"`
			}
			if err := json.Unmarshal(raw, &head); err != nil {
				t.Fatalf("%s %s: %v", tool.Name, side, err)
			}
			if head.Schema != "https://json-schema.org/draft/2020-12/schema" {
				t.Errorf("%s %s: $schema %q, want draft 2020-12", tool.Name, side, head.Schema)
			}
			if want := fmt.Sprintf("urn:dispatchyard:mcp:%s:%s:v1", tool.Name, side); head.ID != want {
				t.Errorf("%s %s: $id %q, want %q", tool.Name, side, head.ID, want)
			}
			if head.Type != "object" {
				t.Errorf("%s %s: type %q, want object", tool.Name, side, head.Type)
			}
		}
	}
}

// Every schema is strict: no object takes properties it does not name,
// every string and array has a size limit, and every required name is a
// property.
func TestSchemasAreStrict(t *testing.T) {
	tools, err := mcpv1.Tools()
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range tools {
		for side, raw := range map[string]json.RawMessage{"input": tool.Input, "output": tool.Output} {
			var node map[string]any
			if err := json.Unmarshal(raw, &node); err != nil {
				t.Fatalf("%s %s: %v", tool.Name, side, err)
			}
			for _, p := range looseness(node, tool.Name+" "+side) {
				t.Error(p)
			}
		}
	}
}

// looseness returns what is not strict in the schema node at path and in
// every schema below it.
func looseness(node map[string]any, path string) []string {
	var p []string
	switch node["type"] {
	case "object":
		if node["additionalProperties"] != false {
			p = append(p, path+": object without additionalProperties false")
		}
		props, _ := node["properties"].(map[string]any)
		req, _ := node["required"].([]any)
		for _, r := range req {
			if _, ok := props[r.(string)]; !ok {
				p = append(p, fmt.Sprintf("%s: requires %v, which is not a property", path, r))
			}
		}
		for name, sub := range props {
			p = append(p, looseness(sub.(map[string]any), path+"."+name)...)
		}
	case "array":
		if _, ok := node["maxItems"]; !ok {
			p = append(p, path+": array without maxItems")
		}
		items, ok := node["items"].(map[string]any)
		if !ok {
			p = append(p, path+": array without an items schema")
		} else {
			p = append(p, looseness(items, path+"[]")...)
		}
	case "string":
		_, limited := node["maxLength"]
		_, enum := node["enum"]
		_, format := node["format"]
		if !limited && !enum {
			p = append(p, path+": string without maxLength or enum")
		}
		if format && node["format"] != "date-time" {
			p = append(p, fmt.Sprintf("%s: format %v", path, node["format"]))
		}
	case "integer", "boolean":
	default:
		p = append(p, fmt.Sprintf("%s: type %v", path, node["type"]))
	}
	for _, key := range []string{"anyOf", "oneOf"} {
		alts, _ := node[key].([]any)
		for _, a := range alts {
			// Alternatives here only name required properties of the node.
			for k := range a.(map[string]any) {
				if k != "required" {
					p = append(p, fmt.Sprintf("%s: %s holds %q", path, key, k))
				}
			}
		}
	}
	if d, _ := node["description"].(string); strings.TrimSpace(d) == "" && !strings.HasSuffix(path, "[]") {
		p = append(p, path+": no description")
	}
	return p
}
