package cedar

import (
	"os"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	policyv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/plugin/policy/v1"
)

func TestParse(t *testing.T) {
	const permit = `permit(principal, action, resource);`
	for name, tc := range map[string]struct{ text, want string }{
		"a permit":           {permit, ""},
		"scopes":             {`permit(principal is Agent, action in [Action::"answer"], resource in Option::"retry");`, ""},
		"no Cedar":           {`permit(`, "parse"},
		"nothing":            {`// later`, "permits nothing"},
		"only a forbid":      {`forbid(principal, action, resource);`, "permits nothing"},
		"a slip in a forbid": {permit + "\n" + `forbid(principal == agent::"bad-bot", action, resource);`, "line 2: unrecognized entity type `agent`"},
		"a slip in a when":   {`permit(principal, action, resource) when { principal == User::"bob" };`, "unrecognized entity type `User`"},
		"a slip in an is":    {`permit(principal is User, action, resource);`, "unrecognized entity type `User`"},
		"another action":     {`permit(principal, action == Action::"deploy", resource);`, "unrecognized action"},
		"an option as agent": {permit + `forbid(principal == Option::"bad-bot", action, resource);`, "unable to find an applicable action"},
		"an agent as option": {permit + `forbid(principal, action, resource == Agent::"retry");`, "unable to find an applicable action"},
		"an agent as text":   {permit + `forbid(principal, action, resource) when { principal == "bad-bot" };`, "not compatible"},
		"no such field":      {permit + `forbid(principal, action, resource) when { context.knd == "x" };`, "`knd`"},
		"another type":       {`permit(principal, action, resource) when { context.kind > 3 };`, "expected Long"},
		"annotations":        {`@id("a") @type("routine") ` + permit, ""},
	} {
		_, err := language{}.Parse(t.Context(), tc.text)
		if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
			t.Errorf("%s: Parse = %v, want %q", name, err, tc.want)
		}
	}
}

func TestDecide(t *testing.T) {
	const retry = `permit(principal, action, resource == Option::"retry")`
	at := timestamppb.New(time.Date(2026, 12, 30, 9, 30, 0, 0, time.UTC))
	b := &policyv1.Blocker{Agent: "build-bot", Kind: "retry-flaky-test", Repo: "acme/shop", Question: "Run it again?", HoldsUp: "the merge",
		Options: []string{"retry", "stop"}, RaisedAt: at, Evidence: []*policyv1.Evidence{{Text: "it failed once", Source: "ci", SeenAt: at}}}
	for name, tc := range map[string]struct {
		text, want string
		fails      bool
	}{
		"kind and repo":        {text: retry + ` when { context.kind == "retry-flaky-test" && context.repo like "acme/*" };`, want: "retry"},
		"question and hold-up": {text: retry + ` when { context.question like "*again*" && context.holds_up == "the merge" };`, want: "retry"},
		"the other options":    {text: retry + ` when { context.options.contains("stop") };`, want: "retry"},
		"evidence":             {text: retry + ` when { context.evidence.contains({"text": "it failed once", "source": "ci", "seen_at": context.raised_at}) };`, want: "retry"},
		"office hours":         {text: retry + ` when { context.raised_at.toTime() >= duration("9h") && context.raised_at.toTime() < duration("17h") };`, want: "retry"},
		"another time":         {text: retry + ` when { context.raised_at.toTime() >= duration("17h") };`},
		"every option":         {text: `permit(principal, action, resource);`, want: "retry stop"},
		"a forbid wins":        {text: `permit(principal, action, resource); forbid(principal, action, resource == Option::"stop");`, want: "retry"},
		"a forbid that fails":  {text: retry + `; forbid(principal, action, resource) when { context.raised_at.offset(duration("9223372036854775807ms")) > context.raised_at };`, fails: true},
		"a permit that fails":  {text: retry + ` when { context.raised_at.offset(duration("9223372036854775807ms")) > context.raised_at };`, fails: true},
	} {
		p, err := language{}.Parse(t.Context(), tc.text)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		got, err := p.Decide(t.Context(), b)
		if strings.Join(got, " ") != tc.want || (err != nil) != tc.fails {
			t.Errorf("%s: Decide = %q, %v; want %q", name, got, err, tc.want)
		}
	}
}

// The policy that the docs show does what they say.
func TestTheDocsPolicy(t *testing.T) {
	b, err := os.ReadFile("../../../docs/policies.md")
	if err != nil {
		t.Fatal(err)
	}
	_, text, _ := strings.Cut(string(b), "```cedar\n")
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
		got, err := p.Decide(t.Context(), &policyv1.Blocker{Agent: "build-bot", Kind: "retry-flaky-test", Question: tc.question,
			Options: []string{"retry", "stop"}, RaisedAt: timestamppb.New(time.Date(2026, 12, 30, tc.hour, 0, 0, 0, time.UTC))})
		if err != nil || strings.Join(got, " ") != tc.want {
			t.Errorf("%s: Decide = %q, %v; want %q", name, got, err, tc.want)
		}
	}
}

func FuzzPolicy(f *testing.F) {
	f.Add(`permit(principal == Agent::"build-bot", action, resource == Option::"retry") when { context.kind like "retry-*" };`)
	b := &policyv1.Blocker{Agent: "build-bot", Options: []string{"retry", "stop"}}
	f.Fuzz(func(t *testing.T, text string) {
		p, err := language{}.Parse(t.Context(), text)
		if err != nil {
			return
		}
		first, err1 := p.Decide(t.Context(), b)
		again, err2 := p.Decide(t.Context(), b)
		if strings.Join(first, "\n") != strings.Join(again, "\n") || (err1 == nil) != (err2 == nil) {
			t.Errorf("Decide = %q, %v and then %q, %v", first, err1, again, err2)
		}
	})
}
