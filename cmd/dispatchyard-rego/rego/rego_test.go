package rego

import (
	"context"
	"encoding/json"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/open-policy-agent/opa/v1/ast"
	"google.golang.org/protobuf/types/known/timestamppb"

	policyv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/plugin/policy/v1"
)

const head = "package dispatchyard\n"

func TestParse(t *testing.T) {
	for name, tc := range map[string]struct{ text, want string }{
		"a choice":            {head + `choose contains "retry" if input.kind == "retry-flaky-test"`, ""},
		"no Rego":             {head + `choose contains`, "rego_parse_error"},
		"another package":     {"package main\n" + `choose contains "retry"`, "package is not dispatchyard"},
		"a package below":     {"package dispatchyard.x\n" + `choose contains "retry"`, "package is not dispatchyard"},
		"no choose":           {head + `chose contains "retry"`, "has no choose"},
		"one value":           {head + `choose := "retry"`, "line 2: choose is not a set"},
		"an object":           {head + `choose["retry"] := true`, "line 2: choose is not a set"},
		"a function":          {head + `choose(x) := x`, "line 2: choose is not a set"},
		"a field with a slip": {head + `choose contains "retry" if input.knd == "x"`, "undefined ref: input.knd"},
		"a slip in evidence":  {head + `choose contains "retry" if input.evidence[_].txt == "x"`, "undefined ref"},
		"evidence":            {head + `choose contains "retry" if { some e in input.evidence; e.text == input.evidence[0]["source"] }`, ""},
		"a slip in some":      {head + `choose contains "retry" if { some e in input.evidence; e.txt == "x" }`, "undefined ref"},
		"a rule by its name":  {head + "bad if input.agent == \"x\"\nchoose contains \"retry\" if not bad", ""},
		"a rule by data":      {head + `choose contains "retry" if not data.dispatchyard.bad["retry"]`, "line 2: data.dispatchyard.bad"},
		"data imported":       {head + "import data.blocked\nchoose contains \"retry\" if not blocked[input.agent]", "not by data"},
		"all of input":        {head + "bad(b) if b.knd == \"x\"\nchoose contains \"retry\" if not bad(input)", "line 3: name a field"},
		"input to a function": {head + `choose contains "retry" if object.get(input, "knd", "") != "x"`, "name a field"},
		"input by a variable": {head + "f := \"knd\"\nchoose contains \"retry\" if not input[f] == \"x\"", "name the field"},
		"evidence likewise":   {head + "f := \"txt\"\nchoose contains \"retry\" if not input.evidence[0][f] == \"x\"", "name the field"},
		"input imported":      {head + "import input as i\nchoose contains \"retry\" if not i[\"knd\"]", "name a field"},
		"a variable unused":   {head + "choose contains \"retry\" if { x := input.kind }", "unused"},
	} {
		_, err := language{}.Parse(t.Context(), tc.text)
		if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
			t.Errorf("%s: Parse = %v, want %q", name, err, tc.want)
		}
	}
}

// A policy reaches nothing but the blocker it is given.
func TestWhatAPolicyMayNotUse(t *testing.T) {
	for name, body := range map[string]string{
		"the network":     `http.send({"method": "GET", "url": "http://127.0.0.1/"}).status_code == 200`,
		"names":           `count(net.lookup_ip_addr("localhost")) > 0`,
		"the environment": `opa.runtime().env.HOME != ""`,
		"the clock":       `time.now_ns() > 0`,
		"chance":          `rand.intn("x", 2) == 1`,
		"a long list":     `count(numbers.range(1, 1000000000)) > 0`,
		"a longer text":   `concat("", [input.kind, input.kind]) != ""`,
		"a format":        `sprintf("%999999d", [1]) != ""`,
		"a template":      `$"{input.kind}{input.kind}" != ""`,
		"a schema":        `json.match_schema({}, {"$ref": "http://127.0.0.1/"})[0]`,
	} {
		if _, err := (language{}).Parse(t.Context(), head+`choose contains "retry" if `+body); err == nil {
			t.Errorf("a policy may use %s", name)
		}
	}
	for _, f := range functions {
		if !capabilities.ContainsBuiltin(f) {
			t.Errorf("there is no function %s", f)
		}
	}
	for _, b := range capabilities.Builtins {
		if b.IsNondeterministic() {
			t.Errorf("%s may give two answers", b.Name)
		}
	}
	if len(capabilities.Builtins) != len(functions) || len(ast.CapabilitiesForThisVersion().Builtins) <= len(functions) {
		t.Errorf("a policy may use %d functions, want %d", len(capabilities.Builtins), len(functions))
	}
}

func blocker() *policyv1.Blocker {
	at := timestamppb.New(time.Date(2026, 12, 30, 9, 30, 0, 0, time.UTC))
	return &policyv1.Blocker{Agent: "build-bot", Kind: "retry-flaky-test", Repo: "acme/shop", Question: "Run it again?", HoldsUp: "the merge",
		Options: []string{"retry", "stop"}, RaisedAt: at, Evidence: []*policyv1.Evidence{{Text: "it failed once", Source: "ci", SeenAt: at}}}
}

func TestDecide(t *testing.T) {
	const retry = `choose contains "retry" if `
	for name, tc := range map[string]struct {
		text, want string
		fails      bool
	}{
		"kind and repo":        {text: retry + `{ input.kind == "retry-flaky-test"; startswith(input.repo, "acme/") }`, want: "retry"},
		"question and hold-up": {text: retry + `{ regex.match("(?i)again", input.question); input.holds_up == "the merge" }`, want: "retry"},
		"evidence":             {text: retry + `{ some e in input.evidence; e.source == "ci"; e.text == "it failed once"; e.seen_at == input.raised_at }`, want: "retry"},
		"office hours":         {text: retry + `{ [hour, _, _] := time.clock(time.parse_rfc3339_ns(input.raised_at)); hour >= 9; hour < 17 }`, want: "retry"},
		"every option":         {text: `choose contains o if some o in input.options`, want: "retry stop"},
		"none":                 {text: retry + `input.agent == "other-bot"`},
		"all but one":          {text: "choose contains o if { some o in input.options; not kept[o] }\nkept contains \"stop\"", want: "retry"},
		"a function that fails": {text: "choose contains \"retry\" if not late\nlate if time.parse_rfc3339_ns(input.repo) > 0",
			fails: true},
		"no text": {text: `choose contains 3`, fails: true},
	} {
		p, err := language{}.Parse(t.Context(), head+tc.text)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		got, err := p.Decide(t.Context(), blocker())
		if strings.Join(got, " ") != tc.want || (err != nil) != tc.fails {
			t.Errorf("%s: Decide = %q, %v; want %q", name, got, err, tc.want)
		}
	}
}

// A policy that would run for years ends with its call.
func TestASlowPolicyIsStopped(t *testing.T) {
	const slow = `choose contains "retry" if {
	some a in input.options; some b in input.options; some c in input.options; some d in input.options; some e in input.options
	some f in input.options; some g in input.options; some h in input.options; some i in input.options; some j in input.options
	count([a, b, c, d, e, f, g, h, i, j]) == 11
}`
	b := blocker()
	b.Options = strings.Split("abcdefghij", "")
	p, err := language{}.Parse(t.Context(), head+slow)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	if got, err := p.Decide(ctx, b); err == nil || time.Since(start) > 700*time.Millisecond {
		t.Errorf("Decide = %q, %v after %v; want an error soon after its time is up", got, err, time.Since(start))
	}
}

// The schema names what the input holds, no more and no less.
func TestTheSchemaIsTheInputs(t *testing.T) {
	var s struct {
		Properties map[string]struct {
			Items struct{ Properties map[string]any }
		}
	}
	if err := json.Unmarshal(inputSchema, &s); err != nil {
		t.Fatal(err)
	}
	in := about(blocker())
	if got, want := slices.Sorted(maps.Keys(s.Properties)), slices.Sorted(maps.Keys(in)); !slices.Equal(got, want) {
		t.Errorf("the schema has %q and the input %q", got, want)
	}
	e, ok := in["evidence"].([]any)[0].(map[string]any)
	if got, want := slices.Sorted(maps.Keys(s.Properties["evidence"].Items.Properties)), slices.Sorted(maps.Keys(e)); !ok || !slices.Equal(got, want) {
		t.Errorf("the schema's evidence has %q and the input's %q", got, want)
	}
}

// The policy that the docs show does what they say.
func TestTheDocsPolicy(t *testing.T) {
	b, err := os.ReadFile("../../../docs/policies.md")
	if err != nil {
		t.Fatal(err)
	}
	_, text, _ := strings.Cut(string(b), "```rego\n")
	text, _, _ = strings.Cut(text, "```")
	p, err := language{}.Parse(t.Context(), text)
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		hour           int
		question, want string
	}{
		"in working hours": {10, "Run it again?", "retry"},
		"at night":         {22, "Run it again?", ""},
		"production":       {10, "Run it again on production?", ""},
	} {
		b := blocker()
		b.Question, b.RaisedAt = tc.question, timestamppb.New(time.Date(2026, 12, 30, tc.hour, 0, 0, 0, time.UTC))
		if got, err := p.Decide(t.Context(), b); err != nil || strings.Join(got, " ") != tc.want {
			t.Errorf("%s: Decide = %q, %v; want %q", name, got, err, tc.want)
		}
	}
}
