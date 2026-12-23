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
	slices.Sort(names)
	if !slices.Equal(names, []string{"release", "request_lease", "subscribe", "wait_for_answer"}) {
		t.Fatalf("changed tools %v, want release, request_lease, subscribe and wait_for_answer", names)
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
// keeps the required list and every property, each the same or widened (a
// longer enum, a higher maxItems), and adds only optional properties. So
// agents built against version 1 keep working. Each changed tool changes at
// least one side beyond its $id and description.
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
		sides := 0
		for side, pair := range map[string][2]json.RawMessage{
			"input":  {v1[i].Input, tool.Input},
			"output": {v1[i].Output, tool.Output},
		} {
			old, cur := decode(t, pair[0]), decode(t, pair[1])
			for _, p := range widening(old, cur, tool.Name+" "+side) {
				t.Error(p)
			}
			if !reflect.DeepEqual(bare(old), bare(cur)) {
				sides++
			}
		}
		if sides == 0 {
			t.Errorf("%s: neither side changed beyond its $id and description", tool.Name)
		}
	}
}

// widening returns how schema cur fails to accept all that schema old
// does, by the rules above, at path and below it.
func widening(old, cur map[string]any, path string) []string {
	var p []string
	for key, v := range old {
		switch key {
		case "$id", "description", "properties", "items", "enum", "maxItems", "maxLength", "maximum":
		default:
			if !reflect.DeepEqual(cur[key], v) {
				p = append(p, fmt.Sprintf("%s: %s changed from %v to %v", path, key, v, cur[key]))
			}
		}
	}
	for _, key := range []string{"maxItems", "maxLength", "maximum"} {
		if o, ok := old[key].(float64); ok {
			if c, ok := cur[key].(float64); !ok || c < o {
				p = append(p, fmt.Sprintf("%s: %s lowered from %v to %v", path, key, o, cur[key]))
			}
		}
	}
	if o, ok := old["enum"].([]any); ok {
		c, _ := cur["enum"].([]any)
		for _, v := range o {
			if !slices.Contains(c, v) {
				p = append(p, fmt.Sprintf("%s: enum lost %v", path, v))
			}
		}
	}
	if o, ok := old["items"].(map[string]any); ok {
		c, _ := cur["items"].(map[string]any)
		p = append(p, widening(o, c, path+" items")...)
	}
	oldProps, _ := old["properties"].(map[string]any)
	curProps, _ := cur["properties"].(map[string]any)
	for name, prop := range oldProps {
		c, ok := curProps[name].(map[string]any)
		if !ok {
			p = append(p, fmt.Sprintf("%s: property %s removed", path, name))
			continue
		}
		p = append(p, widening(prop.(map[string]any), c, path+" "+name)...)
	}
	return p
}

// bare returns schema node without its $id and descriptions, at any depth.
func bare(node map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range node {
		switch k {
		case "$id", "description":
			continue
		}
		if m, ok := v.(map[string]any); ok {
			v = bare(m)
		}
		out[k] = v
	}
	return out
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

// The rule's own check: a narrower schema is caught, a wider one is not.
func TestWideningCatchesANarrowerSchema(t *testing.T) {
	old := map[string]any{"type": "object", "properties": map[string]any{
		"kinds": map[string]any{"type": "array", "maxItems": 3.0, "items": map[string]any{"type": "string", "enum": []any{"a", "b"}}},
		"n":     map[string]any{"type": "integer", "maximum": 10.0},
	}, "required": []any{"kinds"}}
	wider := map[string]any{"type": "object", "properties": map[string]any{
		"kinds": map[string]any{"type": "array", "maxItems": 4.0, "items": map[string]any{"type": "string", "enum": []any{"a", "b", "c"}}},
		"n":     map[string]any{"type": "integer", "maximum": 10.0, "description": "new words"},
		"extra": map[string]any{"type": "string"},
	}, "required": []any{"kinds"}}
	if p := widening(old, wider, "wider"); len(p) != 0 {
		t.Errorf("a wider schema: %v", p)
	}
	for name, narrower := range map[string]func(map[string]any){
		"an enum lost a value": func(m map[string]any) {
			m["properties"].(map[string]any)["kinds"].(map[string]any)["items"].(map[string]any)["enum"] = []any{"a"}
		},
		"maxItems lowered":   func(m map[string]any) { m["properties"].(map[string]any)["kinds"].(map[string]any)["maxItems"] = 2.0 },
		"a property removed": func(m map[string]any) { delete(m["properties"].(map[string]any), "n") },
		"a type changed":     func(m map[string]any) { m["properties"].(map[string]any)["n"].(map[string]any)["type"] = "string" },
		"more required":      func(m map[string]any) { m["required"] = []any{"kinds", "n"} },
	} {
		var cur map[string]any
		b, _ := json.Marshal(wider)
		_ = json.Unmarshal(b, &cur)
		narrower(cur)
		if p := widening(old, cur, name); len(p) == 0 {
			t.Errorf("%s: not caught", name)
		}
	}
}
