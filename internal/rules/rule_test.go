package rules_test

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/marcelomatao/dispatchyard/internal/blocker"
	"github.com/marcelomatao/dispatchyard/internal/rules"
)

const goodFile = `{"rules": [
  {"kind": "retry-flaky-test", "repo": "acme/shop", "options": ["retry", "stop"], "answer": "retry",
   "reason": "A flaky test gets one more run."},
  {"kind": "retry-flaky-test", "repo": "acme/site", "options": ["retry", "stop"], "answer": "stop"}
]}`

func TestParseFile(t *testing.T) {
	got, err := rules.ParseFile([]byte(goodFile))
	if err != nil || len(got) != 2 {
		t.Fatalf("%+v, %v", got, err)
	}
	want := rules.Rule{Kind: "retry-flaky-test", Repo: "acme/shop", Options: []string{"retry", "stop"},
		Answer: "retry", Reason: "A flaky test gets one more run."}
	if !got[0].Equal(want) || got[1].Answer != "stop" || got[1].Reason != "" {
		t.Errorf("read %+v", got)
	}
}

// Every bad file is refused whole, with a message that names the problem.
func TestParseFileRefuses(t *testing.T) {
	rule := func(field, value string) string {
		f := map[string]string{"kind": `"k"`, "repo": `"r"`, "options": `["a","b"]`, "answer": `"a"`}
		if field != "" {
			f[field] = value
		}
		var parts []string
		for k, v := range f {
			if v != "" {
				parts = append(parts, fmt.Sprintf("%q: %s", k, v))
			}
		}
		return "{" + strings.Join(parts, ", ") + "}"
	}
	file := func(rs ...string) string { return `{"rules": [` + strings.Join(rs, ",") + `]}` }
	if _, err := rules.ParseFile([]byte(file(rule("", "")))); err != nil {
		t.Fatalf("the rule the cases change is refused: %v", err)
	}
	cases := map[string]struct{ file, want string }{
		"nothing":                  {"", "not a JSON object"},
		"a list":                   {"[]", "not a JSON object"},
		"text after the object":    {file(rule("", "")) + "{}", "not a JSON object"},
		"no rules":                 {"{}", `"rules" is not a list`},
		"an empty list":            {file(), `"rules" is not a list`},
		"null":                     {`{"rules": null}`, `"rules" is not a list`},
		"an unknown key":           {`{"rules": [], "level": "B"}`, `unknown key "level"`},
		"another case":             {`{"Rules": []}`, `unknown key "Rules"`},
		"a rule's unknown key":     {file(rule("level", `"B"`)), `rule 1: unknown key "level"; the keys are kind, repo, options, answer, policy, reason`},
		"a rule's other case":      {file(rule("Answer", `"b"`)), `rule 1: unknown key "Answer"`},
		"a number":                 {file(rule("repo", "7")), "rule 1: "},
		"no kind":                  {file(rule("kind", "")), "rule 1: rules: invalid rule: kind is not"},
		"a wildcard kind":          {file(rule("kind", `"*"`)), "kind is not"},
		"no repo":                  {file(rule("repo", "")), "repo is not set"},
		"a long repo":              {file(rule("repo", `"`+strings.Repeat("r", blocker.MaxRepoLen+1)+`"`)), "repo is over"},
		"no options":               {file(rule("options", "")), "lists 0 options"},
		"one option":               {file(rule("options", `["a"]`)), "lists 1 options"},
		"a repeated option":        {file(rule("options", `["a","b","a"]`)), "option 3 repeats"},
		"an empty option":          {file(rule("options", `["a",""]`)), "option 2 is not set"},
		"no answer":                {file(rule("answer", "")), "answer is not one of its options"},
		"another answer":           {file(rule("answer", `"c"`)), "answer is not one of its options"},
		"a control character":      {file(rule("reason", `"a\u0007b"`)), "reason holds a control or format character"},
		"a format character":       {file(rule("reason", `"a\u202eb"`)), "reason holds a control or format character"},
		"one in an option":         {file(rule("options", `["a\u200b","b"]`)), "option 1 holds a control or format character"},
		"a secret":                 {file(rule("reason", `"use ghp_FAKEexample000000000000000000000000X"`)), "reason holds what looks like a secret"},
		"two for one kind":         {file(rule("", ""), rule("answer", `"b"`)), "rule 2: rule 1 is for the same kind and repo"},
		"bytes that are not UTF-8": {file(rule("reason", "\"\xff\"")), "not UTF-8"},
		"too many":                 {file(strings.Split(strings.Repeat("{}|", rules.MaxRules)+"{}", "|")...), "257 rules, over 256"},
		"too large":                {strings.Repeat(" ", rules.MaxFileSize+1), "over 1048576 bytes"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got, err := rules.ParseFile([]byte(tc.file))
			if !errors.Is(err, rules.ErrInvalid) || got != nil {
				t.Fatalf("%+v, %v; want ErrInvalid", got, err)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("the message is %q, want it to say %q", err, tc.want)
			}
			if strings.Contains(err.Error(), "ghp_") {
				t.Errorf("the message repeats the secret: %q", err)
			}
		})
	}
}

// One bad file names every bad rule, so an admin mends it in one go.
func TestParseFileNamesEveryProblem(t *testing.T) {
	_, err := rules.ParseFile([]byte(`{"rules": [{"kind": "K"}, {"kind": "k", "repo": "r", "options": ["a","b"], "answer": "z"}]}`))
	for _, want := range []string{"rule 1: ", "kind is not", "repo is not set", "rule 2: ", "answer is not one"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%v does not say %q", err, want)
		}
	}
}

// A rule covers its own kind, repository and options, and nothing else.
func TestCovers(t *testing.T) {
	r := rules.Rule{Kind: "retry", Repo: "acme/shop", Options: []string{"yes", "no"}, Answer: "yes"}
	b := blocker.Blocker{Kind: "retry", Repo: "acme/shop", Options: []string{"no", "yes"}}
	if !r.Covers(b) {
		t.Error("the rule does not cover its own kind of blocker")
	}
	for name, change := range map[string]func(*blocker.Blocker){
		"another kind":       func(b *blocker.Blocker) { b.Kind = "retry-all" },
		"another repo":       func(b *blocker.Blocker) { b.Repo = "acme/shop2" },
		"no kind":            func(b *blocker.Blocker) { b.Kind = "" },
		"no repo":            func(b *blocker.Blocker) { b.Repo = "" },
		"no options":         func(b *blocker.Blocker) { b.Options = nil },
		"one more option":    func(b *blocker.Blocker) { b.Options = []string{"yes", "no", "delete it"} },
		"one fewer":          func(b *blocker.Blocker) { b.Options = []string{"yes"} },
		"another option":     func(b *blocker.Blocker) { b.Options = []string{"yes", "never"} },
		"the repo's capital": func(b *blocker.Blocker) { b.Repo = "Acme/shop" },
	} {
		c := b
		change(&c)
		if r.Covers(c) {
			t.Errorf("the rule covers a blocker with %s", name)
		}
	}
	if (rules.Rule{}).Covers(blocker.Blocker{}) {
		t.Error("an empty rule covers a blocker with no kind")
	}
}

// Whatever a file holds, ParseFile returns either no rule or rules that
// each pass their own check, one for each kind and repository.
func FuzzParseFile(f *testing.F) {
	f.Add([]byte(goodFile))
	f.Add([]byte(`{"rules": [{"kind": "k", "repo": "r", "options": ["a","b"], "answer": "a"}]}`))
	f.Add([]byte(`{"rules": [{}]}`))
	f.Fuzz(func(t *testing.T, b []byte) {
		got, err := rules.ParseFile(b)
		if err != nil {
			if !errors.Is(err, rules.ErrInvalid) || got != nil {
				t.Fatalf("%+v, %v", got, err)
			}
			return
		}
		seen := map[[2]string]bool{}
		for _, r := range got {
			if err := r.Check(); err != nil || seen[[2]string{r.Kind, r.Repo}] {
				t.Fatalf("accepted %+v: %v", r, err)
			}
			seen[[2]string{r.Kind, r.Repo}] = true
		}
	})
}
