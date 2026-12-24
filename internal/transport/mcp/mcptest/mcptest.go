// Package mcptest holds checks that tests of the broker's MCP transports
// share.
package mcptest

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	mcpv3 "github.com/marcelomatao/dispatchyard/api/dispatchyard/mcp/v3"
)

// CheckTools lists the tools on cs and checks they are the phase 1 tools,
// each with its description and its newest published schemas (version 2's
// where it changed them, version 1's otherwise), and no others.
func CheckTools(t *testing.T, cs *mcp.ClientSession) {
	t.Helper()
	want, err := mcpv3.Tools()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var got []*mcp.Tool
	for tool, err := range cs.Tools(ctx, nil) {
		if err != nil {
			t.Fatalf("list tools: %v", err)
		}
		got = append(got, tool)
	}
	byName := make(map[string]*mcp.Tool, len(got))
	for _, g := range got {
		byName[g.Name] = g
	}
	if len(got) != len(want) || len(byName) != len(want) {
		t.Errorf("listed %d tools, want the %d phase 1 tools", len(got), len(want))
	}
	for _, w := range want {
		g, ok := byName[w.Name]
		if !ok {
			t.Errorf("%s is not listed", w.Name)
			continue
		}
		if g.Description != w.Description {
			t.Errorf("%s: description %q, want %q", w.Name, g.Description, w.Description)
		}
		if !sameJSON(t, g.InputSchema, w.Input) {
			t.Errorf("%s: input schema %v differs from %s.input.json", w.Name, g.InputSchema, w.Name)
		}
		if !sameJSON(t, g.OutputSchema, w.Output) {
			t.Errorf("%s: output schema %v differs from %s.output.json", w.Name, g.OutputSchema, w.Name)
		}
	}
}

// sameJSON reports whether got, as the client decoded it, is the JSON in
// want.
func sameJSON(t *testing.T, got any, want json.RawMessage) bool {
	t.Helper()
	b, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	var g, w any
	if err := json.Unmarshal(b, &g); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(want, &w); err != nil {
		t.Fatal(err)
	}
	return reflect.DeepEqual(g, w)
}
