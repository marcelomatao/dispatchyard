package mcpv3_test

import (
	"encoding/json"
	"maps"
	"slices"
	"testing"

	mcpv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/mcp/v1"
	mcpv2 "github.com/marcelomatao/dispatchyard/api/dispatchyard/mcp/v2"
	mcpv3 "github.com/marcelomatao/dispatchyard/api/dispatchyard/mcp/v3"
)

// The broker serves version 2's tools, in their order, with version 3's
// request_lease and version 2's bytes everywhere else.
func TestToolsAreVersionTwoWithTheChangedSchemas(t *testing.T) {
	v2, err := mcpv2.Tools()
	if err != nil {
		t.Fatal(err)
	}
	served, err := mcpv3.Tools()
	if err != nil {
		t.Fatal(err)
	}
	if len(served) != len(v2) {
		t.Fatalf("%d tools served, want version 2's %d", len(served), len(v2))
	}
	for i, s := range served {
		old := v2[i]
		same := string(s.Input) == string(old.Input) && string(s.Output) == string(old.Output)
		if s.Name != old.Name || s.Description != old.Description || same == (s.Name == "request_lease") {
			t.Errorf("tool %d: %s, the same schemas as version 2: %v", i, s.Name, same)
		}
	}
	if mcpv3.Version != "v3" {
		t.Errorf("Version = %q", mcpv3.Version)
	}
}

// Version 3 of request_lease takes every version 2 input and adds output
// v3, and its output adds only the start token.
func TestRequestLeaseVersionThree(t *testing.T) {
	changed, err := mcpv3.Changed()
	if err != nil || len(changed) != 1 {
		t.Fatalf("changed %v, %v", changed, err)
	}
	v2, err := mcpv2.Changed()
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(v2, func(t mcpv1.Tool) bool { return t.Name == "request_lease" })
	var in, out, oldIn, oldOut struct {
		ID         string `json:"$id"`
		Properties map[string]struct {
			Enum []string `json:"enum"`
		} `json:"properties"`
		Additional bool `json:"additionalProperties"`
	}
	if err := json.Unmarshal(changed[0].Input, &in); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(changed[0].Output, &out); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(v2[i].Input, &oldIn); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(v2[i].Output, &oldOut); err != nil {
		t.Fatal(err)
	}
	keys := func(m map[string]struct {
		Enum []string `json:"enum"`
	}) []string {
		return slices.Sorted(maps.Keys(m))
	}
	if !slices.Equal(keys(in.Properties), keys(oldIn.Properties)) {
		t.Errorf("input properties %v, want version 2's %v", keys(in.Properties), keys(oldIn.Properties))
	}
	if want := slices.Sorted(slices.Values(append(keys(oldOut.Properties), "start_token"))); !slices.Equal(keys(out.Properties), want) {
		t.Errorf("output properties %v, want %v", keys(out.Properties), want)
	}
	if in.ID != "urn:dispatchyard:mcp:request_lease:input:v3" || out.ID != "urn:dispatchyard:mcp:request_lease:output:v3" {
		t.Errorf("$id %s and %s", in.ID, out.ID)
	}
	if got := in.Properties["output_version"].Enum; !slices.Equal(got, []string{"v1", "v2", "v3"}) {
		t.Errorf("output_version %v", got)
	}
	if _, ok := out.Properties["start_token"]; !ok || out.Additional {
		t.Errorf("the output has no start_token, or is not strict: %+v", out)
	}
}
