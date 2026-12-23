package mcptransport

import (
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/marcelomatao/dispatchyard/internal/transport/mcp/mcptest"
)

// connect serves a new broker MCP server on an in-memory transport and
// returns a client session on it, closed when the test ends.
func connect(t *testing.T) *mcp.ClientSession {
	t.Helper()
	srv, err := NewServer(ServerOptions{Version: "test"})
	if err != nil {
		t.Fatal(err)
	}
	st, ct := mcp.NewInMemoryTransports()
	ss, err := srv.Connect(t.Context(), st, nil)
	if err != nil {
		t.Fatal(err)
	}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test-agent", Version: "test"}, nil).
		Connect(t.Context(), ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cs.Close()
		_ = ss.Wait()
	})
	return cs
}

// A client lists the phase 1 tools with their published schemas.
func TestServerListsTheToolsWithTheirSchemas(t *testing.T) {
	mcptest.CheckTools(t, connect(t))
}

// Until each tool is built, calling it is a tool error that says so, not a
// protocol error and not a silent success.
func TestToolsAreNotAvailableYet(t *testing.T) {
	cs := connect(t)
	calls := map[string]map[string]any{
		"register":        {"label": "build"},
		"heartbeat":       {"session_id": "s1"},
		"raise_blocker":   {"session_id": "s1", "question": "Ship it?", "holds_up": "the release", "level": "C"},
		"wait_for_answer": {"blocker_id": "b1"},
		"answer":          {"blocker_id": "b1", "text": "yes", "reason": "tests pass"},
		"subscribe":       {"kinds": []string{"blocker"}},
	}
	for name, args := range calls {
		t.Run(name, func(t *testing.T) {
			res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: name, Arguments: args})
			if err != nil {
				t.Fatalf("CallTool: %v", err)
			}
			if !res.IsError {
				t.Fatalf("the call succeeded: %+v", res)
			}
			if got := text(res); !strings.Contains(got, name+" is not available yet") {
				t.Errorf("the error says %q, want it to say %s is not available yet", got, name)
			}
			if res.StructuredContent != nil {
				t.Errorf("an error carries structured content: %v", res.StructuredContent)
			}
		})
	}
}

// Arguments the schema does not allow are refused before any handler runs.
func TestToolsRefuseArgumentsTheSchemaDoesNotAllow(t *testing.T) {
	cs := connect(t)
	for name, c := range map[string]struct {
		tool string
		args map[string]any
	}{
		"unknown property":      {"heartbeat", map[string]any{"session_id": "s1", "extra": 1}},
		"missing required":      {"raise_blocker", map[string]any{"session_id": "s1", "question": "q", "level": "C"}},
		"string too long":       {"heartbeat", map[string]any{"session_id": strings.Repeat("a", 129)}},
		"level out of range":    {"raise_blocker", map[string]any{"session_id": "s1", "question": "q", "holds_up": "x", "level": "E"}},
		"answer with no choice": {"answer", map[string]any{"blocker_id": "b1", "reason": "r"}},
		"unknown event kind":    {"subscribe", map[string]any{"kinds": []string{"machine"}}},
		"id with a slash":       {"wait_for_answer", map[string]any{"blocker_id": "../b1"}},
	} {
		t.Run(name, func(t *testing.T) {
			res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: c.tool, Arguments: c.args})
			if err != nil {
				t.Fatalf("CallTool: %v", err)
			}
			if !res.IsError {
				t.Fatalf("the call succeeded: %+v", res)
			}
			if got := text(res); strings.Contains(got, "not available yet") {
				t.Errorf("the handler ran on arguments the schema refuses: %q", got)
			}
		})
	}
}

// text returns the text of a result's content.
func text(res *mcp.CallToolResult) string {
	var b strings.Builder
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			b.WriteString(tc.Text)
		}
	}
	return b.String()
}
