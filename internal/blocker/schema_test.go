package blocker

import (
	"encoding/json"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	mcpv3 "github.com/marcelomatao/dispatchyard/api/dispatchyard/mcp/v3"
)

// schemaNode is the part of a JSON schema the limits live in.
type schemaNode struct {
	Type                 string                `json:"type"`
	Properties           map[string]schemaNode `json:"properties"`
	Required             []string              `json:"required"`
	Items                *schemaNode           `json:"items"`
	MinLength            *int                  `json:"minLength"`
	MaxLength            *int                  `json:"maxLength"`
	MinItems             *int                  `json:"minItems"`
	MaxItems             *int                  `json:"maxItems"`
	UniqueItems          bool                  `json:"uniqueItems"`
	Pattern              string                `json:"pattern"`
	Format               string                `json:"format"`
	Enum                 []string              `json:"enum"`
	AdditionalProperties *bool                 `json:"additionalProperties"`
}

func raiseBlockerSchema(t *testing.T) schemaNode {
	t.Helper()
	tools, err := mcpv3.Tools()
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range tools {
		if tool.Name == "raise_blocker" {
			var s schemaNode
			if err := json.Unmarshal(tool.Input, &s); err != nil {
				t.Fatal(err)
			}
			return s
		}
	}
	t.Fatal("no raise_blocker tool in the published schemas")
	return schemaNode{}
}

func intOf(t *testing.T, name string, p *int) int {
	t.Helper()
	if p == nil {
		t.Fatalf("the schema has no %s", name)
	}
	return *p
}

// The Go limits are the published schema's, so the two cannot drift apart.
func TestLimitsMatchThePublishedSchema(t *testing.T) {
	s := raiseBlockerSchema(t)
	p := s.Properties
	ev := p["evidence"].Items
	if ev == nil {
		t.Fatal("evidence has no items schema")
	}
	cases := []struct {
		name      string
		schema, g int
	}{
		{"session_id maxLength", intOf(t, "session_id maxLength", p["session_id"].MaxLength), MaxSessionIDLen},
		{"question maxLength", intOf(t, "question maxLength", p["question"].MaxLength), MaxQuestionLen},
		{"options minItems", intOf(t, "options minItems", p["options"].MinItems), MinOptions},
		{"options maxItems", intOf(t, "options maxItems", p["options"].MaxItems), MaxOptions},
		{"options item maxLength", intOf(t, "option maxLength", p["options"].Items.MaxLength), MaxOptionLen},
		{"holds_up maxLength", intOf(t, "holds_up maxLength", p["holds_up"].MaxLength), MaxHoldsUpLen},
		{"evidence maxItems", intOf(t, "evidence maxItems", p["evidence"].MaxItems), MaxEvidence},
		{"seen_at maxLength", intOf(t, "seen_at maxLength", ev.Properties["seen_at"].MaxLength), MaxSeenAtLen},
		{"text maxLength", intOf(t, "text maxLength", ev.Properties["text"].MaxLength), MaxEvidenceTextLen},
		{"source maxLength", intOf(t, "source maxLength", ev.Properties["source"].MaxLength), MaxSourceLen},
		{"deadline maxLength", intOf(t, "deadline maxLength", p["deadline"].MaxLength), MaxDeadlineLen},
		{"kind maxLength", intOf(t, "kind maxLength", p["kind"].MaxLength), MaxKindLen},
		{"repo maxLength", intOf(t, "repo maxLength", p["repo"].MaxLength), MaxRepoLen},
	}
	for _, tc := range cases {
		if tc.schema != tc.g {
			t.Errorf("%s: schema %d, Go %d", tc.name, tc.schema, tc.g)
		}
	}
	// Every text field the Go checks hold to a minimum of one character.
	for name, n := range map[string]schemaNode{
		"session_id": p["session_id"], "question": p["question"], "holds_up": p["holds_up"],
		"option": *p["options"].Items, "text": ev.Properties["text"], "source": ev.Properties["source"],
		"kind": p["kind"], "repo": p["repo"],
	} {
		if got := intOf(t, name+" minLength", n.MinLength); got != 1 {
			t.Errorf("%s minLength: schema %d, Go 1", name, got)
		}
	}
	if !p["options"].UniqueItems {
		t.Error("the schema no longer asks for unique options; the Go check does")
	}
	if !slices.Equal(p["level"].Enum, []string{"A", "B", "C", "D"}) {
		t.Errorf("level enum: schema %q, Go A to D", p["level"].Enum)
	}
	for _, f := range []string{"deadline", "seen_at"} {
		n := p[f]
		if f == "seen_at" {
			n = ev.Properties[f]
		}
		if n.Format != "date-time" {
			t.Errorf("%s format: schema %q, Go date-time", f, n.Format)
		}
	}
}

func TestRequiredFieldsMatchThePublishedSchema(t *testing.T) {
	s := raiseBlockerSchema(t)
	if want := []string{"session_id", "question", "holds_up", "level"}; !sameSet(s.Required, want) {
		t.Errorf("required: schema %q, Go %q", s.Required, want)
	}
	if want := []string{"seen_at", "text"}; !sameSet(s.Properties["evidence"].Items.Required, want) {
		t.Errorf("evidence required: schema %q, Go %q", s.Properties["evidence"].Items.Required, want)
	}
	for name, n := range map[string]schemaNode{"input": s, "evidence": *s.Properties["evidence"].Items} {
		if n.AdditionalProperties == nil || *n.AdditionalProperties {
			t.Errorf("%s allows unknown fields; Input has no place for them", name)
		}
	}
}

// Input has exactly the schema's fields, under the same JSON names.
func TestInputFieldsMatchThePublishedSchema(t *testing.T) {
	s := raiseBlockerSchema(t)
	if got, want := jsonNames(reflect.TypeFor[Input]()), keys(s.Properties); !sameSet(got, want) {
		t.Errorf("Input fields %q, schema properties %q", got, want)
	}
	ev := s.Properties["evidence"].Items.Properties
	if got, want := jsonNames(reflect.TypeFor[EvidenceInput]()), keys(ev); !sameSet(got, want) {
		t.Errorf("EvidenceInput fields %q, schema properties %q", got, want)
	}
}

// The Go session id check accepts what the schema's pattern accepts.
func TestSessionIDCheckMatchesThePublishedPattern(t *testing.T) {
	re, err := regexp.Compile(raiseBlockerSchema(t).Properties["session_id"].Pattern)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"a", "Z9", "a_b-c", "a b", "a/b", "é", "a.b", "a\n", "ab:", "-_", "x\x00"} {
		if got, want := validSessionID(id), re.MatchString(id); got != want {
			t.Errorf("session id %q: Go %v, schema %v", id, got, want)
		}
	}
}

// The Go kind check accepts what the schema's pattern accepts.
func TestKindCheckMatchesThePublishedPattern(t *testing.T) {
	re, err := regexp.Compile(raiseBlockerSchema(t).Properties["kind"].Pattern)
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"a", "retry-flaky-test", "0", "-", "A", "a_b", "a b", "é", "a\n", "", "a.b"} {
		if got, want := ValidKind(k), re.MatchString(k); got != want {
			t.Errorf("kind %q: Go %v, schema %v", k, got, want)
		}
	}
}

func jsonNames(typ reflect.Type) []string {
	var out []string
	for i := range typ.NumField() {
		name, _, _ := strings.Cut(typ.Field(i).Tag.Get("json"), ",")
		out = append(out, name)
	}
	return out
}

func keys(m map[string]schemaNode) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}

func sameSet(a, b []string) bool {
	a, b = slices.Clone(a), slices.Clone(b)
	slices.Sort(a)
	slices.Sort(b)
	return slices.Equal(a, b)
}
