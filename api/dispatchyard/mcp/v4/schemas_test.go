package mcpv4_test

import (
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"testing"

	mcpv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/mcp/v1"
	mcpv3 "github.com/marcelomatao/dispatchyard/api/dispatchyard/mcp/v3"
	mcpv4 "github.com/marcelomatao/dispatchyard/api/dispatchyard/mcp/v4"
)

type schema struct {
	ID         string                     `json:"$id"`
	Properties map[string]json.RawMessage `json:"properties"`
	Required   []string                   `json:"required"`
	Additional *bool                      `json:"additionalProperties"`
}

// The broker serves version 3's tools, in their order, with version 4's
// request_lease and release, and version 3's bytes everywhere else. Each of
// the two takes and gives all that version 3's does, and adds only optional
// fields.
func TestVersionFourOnlyAdds(t *testing.T) {
	old, err := mcpv3.Tools()
	if err != nil {
		t.Fatal(err)
	}
	served, err := mcpv4.Tools()
	if err != nil {
		t.Fatal(err)
	}
	if mcpv4.Version != "v4" || len(served) != len(old) {
		t.Fatalf("version %q with %d tools, want v4 with %d", mcpv4.Version, len(served), len(old))
	}
	added := map[string][2][]string{
		"request_lease": {{"can_wait", "level", "task_class"}, nil},
		"release":       {{"outcome"}, {"outcome", "review"}},
	}
	for i, s := range served {
		was := old[i]
		if s.Name != was.Name || s.Description != was.Description {
			t.Errorf("tool %d is %s, want %s as it was described", i, s.Name, was.Name)
		}
		adds, changed := added[s.Name]
		if !changed {
			if string(s.Input) != string(was.Input) || string(s.Output) != string(was.Output) {
				t.Errorf("%s changed", s.Name)
			}
			continue
		}
		for part, pair := range map[string][2]json.RawMessage{"input": {was.Input, s.Input}, "output": {was.Output, s.Output}} {
			var a, b schema
			if err := errors.Join(json.Unmarshal(pair[0], &a), json.Unmarshal(pair[1], &b)); err != nil {
				t.Fatal(err)
			}
			want := adds[0]
			if part == "output" {
				want = adds[1]
			}
			var news []string
			for _, name := range slices.Sorted(maps.Keys(b.Properties)) {
				if p, ok := a.Properties[name]; !ok {
					news = append(news, name)
				} else if !same(p, b.Properties[name]) {
					t.Errorf("%s's %s changed %s", s.Name, part, name)
				}
			}
			if !slices.Equal(news, want) || len(b.Properties) != len(a.Properties)+len(want) {
				t.Errorf("%s's %s adds %v, want %v", s.Name, part, news, want)
			}
			if b.ID != "urn:dispatchyard:mcp:"+s.Name+":"+part+":v4" || !slices.Equal(a.Required, b.Required) || b.Additional == nil || *b.Additional {
				t.Errorf("%s's %s: $id %s, required %v, or it is not strict", s.Name, part, b.ID, b.Required)
			}
		}
	}
	if changed, err := mcpv4.Changed(); err != nil || !slices.EqualFunc(changed, []string{"request_lease", "release"},
		func(t mcpv1.Tool, name string) bool { return t.Name == name }) {
		t.Errorf("changed %v, %v", changed, err)
	}
}

func same(a, b json.RawMessage) bool {
	var x, y any
	if json.Unmarshal(a, &x) != nil || json.Unmarshal(b, &y) != nil {
		return false
	}
	p, err1 := json.Marshal(x)
	q, err2 := json.Marshal(y)
	return err1 == nil && err2 == nil && string(p) == string(q)
}
