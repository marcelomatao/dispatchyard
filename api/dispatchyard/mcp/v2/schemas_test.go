package mcpv2_test

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	mcpv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/mcp/v1"
	mcpv2 "github.com/marcelomatao/dispatchyard/api/dispatchyard/mcp/v2"
)

func decode(t *testing.T, raw json.RawMessage) map[string]any {
	t.Helper()
	var node map[string]any
	if err := json.Unmarshal(raw, &node); err != nil {
		t.Fatal(err)
	}
	return node
}

// The broker serves the version 1 tools, in their order, with version 2's
// schemas where it changed them and version 1's bytes everywhere else.
func TestToolsAreVersionOneWithTheChangedSchemas(t *testing.T) {
	v1, err := mcpv1.Tools()
	if err != nil {
		t.Fatal(err)
	}
	served, err := mcpv2.Tools()
	if err != nil {
		t.Fatal(err)
	}
	changed, err := mcpv2.Changed()
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(changed))
	for _, c := range changed {
		names = append(names, c.Name)
	}
	if !slices.Equal(names, []string{"wait_for_answer", "release"}) && !slices.Equal(names, []string{"release", "wait_for_answer"}) {
		t.Fatalf("changed tools %v, want wait_for_answer and release", names)
	}
	if len(served) != len(v1) {
		t.Fatalf("%d tools served, want version 1's %d", len(served), len(v1))
	}
	for i, s := range served {
		old := v1[i]
		if s.Name != old.Name || s.Description != old.Description {
			t.Errorf("tool %d: %s %q, want %s %q", i, s.Name, s.Description, old.Name, old.Description)
		}
		isChanged := slices.ContainsFunc(changed, func(c mcpv1.Tool) bool { return c.Name == s.Name })
		same := string(s.Input) == string(old.Input) && string(s.Output) == string(old.Output)
		if same == isChanged {
			t.Errorf("%s: schemas the same as version 1: %v; changed in version 2: %v", s.Name, same, isChanged)
		}
	}
	if mcpv2.Version != "v2" {
		t.Errorf("Version = %q", mcpv2.Version)
	}
}

// Each version 2 schema names its draft and its version, and is strict.
func TestSchemasCarryTheirVersionAndAreStrict(t *testing.T) {
	changed, err := mcpv2.Changed()
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range changed {
		for side, raw := range map[string]json.RawMessage{"input": tool.Input, "output": tool.Output} {
			node := decode(t, raw)
			if node["$schema"] != "https://json-schema.org/draft/2020-12/schema" || node["type"] != "object" {
				t.Errorf("%s %s: $schema %v, type %v", tool.Name, side, node["$schema"], node["type"])
			}
			if want := fmt.Sprintf("urn:dispatchyard:mcp:%s:%s:v2", tool.Name, side); node["$id"] != want {
				t.Errorf("%s %s: $id %v, want %s", tool.Name, side, node["$id"], want)
			}
			for _, p := range looseness(node, tool.Name+" "+side) {
				t.Error(p)
			}
		}
	}
}

// A version 2 schema accepts everything its version 1 schema does: it
// keeps every property's schema and the required list, and adds only
// optional properties. So agents built against version 1 keep working.
func TestSchemasAcceptWhatVersionOneAccepts(t *testing.T) {
	v1, err := mcpv1.Tools()
	if err != nil {
		t.Fatal(err)
	}
	changed, err := mcpv2.Changed()
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range changed {
		i := slices.IndexFunc(v1, func(o mcpv1.Tool) bool { return o.Name == tool.Name })
		for side, pair := range map[string][2]json.RawMessage{
			"input":  {v1[i].Input, tool.Input},
			"output": {v1[i].Output, tool.Output},
		} {
			old, cur := decode(t, pair[0]), decode(t, pair[1])
			for key, v := range old {
				switch key {
				case "$id", "description", "properties":
				default:
					if !reflect.DeepEqual(cur[key], v) {
						t.Errorf("%s %s: %s changed from %v to %v", tool.Name, side, key, v, cur[key])
					}
				}
			}
			oldProps, _ := old["properties"].(map[string]any)
			curProps, _ := cur["properties"].(map[string]any)
			for name, p := range oldProps {
				if !reflect.DeepEqual(curProps[name], p) {
					t.Errorf("%s %s: property %s changed", tool.Name, side, name)
				}
			}
			if len(curProps) <= len(oldProps) {
				t.Errorf("%s %s: no property added", tool.Name, side)
			}
		}
	}
}

// looseness returns what is not strict in the schema node at path and in
// every schema below it, by version 1's rules.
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
		if !limited && !enum {
			p = append(p, path+": string without maxLength or enum")
		}
		if f, ok := node["format"]; ok && f != "date-time" {
			p = append(p, fmt.Sprintf("%s: format %v", path, f))
		}
	case "integer", "boolean":
	default:
		p = append(p, fmt.Sprintf("%s: type %v", path, node["type"]))
	}
	if d, _ := node["description"].(string); strings.TrimSpace(d) == "" {
		p = append(p, path+": no description")
	}
	return p
}
