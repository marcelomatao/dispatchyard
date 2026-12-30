// Package rego is the policy plugin for rules written in Rego, the language
// of Open Policy Agent. A policy is a module of package dispatchyard, whose
// set "choose" holds the options it chooses for the blocker in "input".
package rego

import (
	"bytes"
	"context"
	_ "embed" // the manifest and the input's schema
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/open-policy-agent/opa/v1/ast"
	"github.com/open-policy-agent/opa/v1/rego"
	"github.com/open-policy-agent/opa/v1/util"
	"google.golang.org/protobuf/types/known/timestamppb"

	policyv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/plugin/policy/v1"
	"github.com/marcelomatao/dispatchyard/internal/plugins/policy"
)

// Manifest is the plugin's manifest, which its publisher signs with its
// program and ships beside it as PROGRAM.manifest.json.
//
//go:embed manifest.json
var Manifest []byte

const (
	module = "policy.rego"
	pkg    = "data.dispatchyard"
	choose = "choose"
)

// functions are the built-in functions a policy may use. Each depends on its
// arguments alone, and its result is not much longer than they are: no
// policy can reach the network, the environment or the clock, or fill the
// memory by doubling a text in every rule.
var functions = []string{
	"eq", "equal", "assign", "neq", "lt", "lte", "gt", "gte", "internal.member_2", "internal.member_3",
	"plus", "minus", "abs", "count", "sum", "min", "max", "to_number", "and", "or",
	"contains", "startswith", "endswith", "lower", "upper", "substring", "indexof", "split",
	"trim", "trim_left", "trim_right", "trim_prefix", "trim_suffix", "trim_space",
	"regex.match", "regex.is_valid", "object.get", "object.keys",
	"is_number", "is_string", "is_boolean", "is_array", "is_set", "is_object", "is_null",
	"time.parse_rfc3339_ns", "time.parse_duration_ns", "time.date", "time.clock", "time.weekday",
}

var capabilities = func() *ast.Capabilities {
	c := ast.CapabilitiesForThisVersion()
	c.Builtins = slices.DeleteFunc(c.Builtins, func(b *ast.Builtin) bool { return !slices.Contains(functions, b.Name) })
	c.AllowNet = []string{}
	return c
}()

// inputSchema says what about returns. With it, a policy that reads a field
// the input does not have is refused when it is checked: Rego would take the
// field for undefined, and a slip in a rule that keeps an option out would
// keep nothing out.
//
//go:embed input.schema.json
var inputSchema []byte

// schemas returns inputSchema as the compiler takes it.
func schemas() (*ast.SchemaSet, error) {
	var v any
	if err := util.NewJSONDecoder(bytes.NewReader(inputSchema)).Decode(&v); err != nil {
		return nil, err
	}
	s := ast.NewSchemaSet()
	s.Put(ast.SchemaRootRef, v)
	return s, nil
}

// Main is the plugin's program. A few rules that each use the one before twice
// take OPA's compiler hours, and nothing stops it, so each call has a process
// of its own.
func Main() { policy.MainApart(Manifest, language{}) }

type language struct{}

// Parse implements policy.Language.
func (language) Parse(_ context.Context, text string) (policy.Decider, error) {
	m, err := ast.ParseModuleWithOpts(module, text, ast.ParserOptions{Capabilities: capabilities, RegoVersion: ast.RegoV1})
	if err != nil {
		return nil, err
	}
	if m.Package.Path.String() != pkg {
		return nil, errors.New("the policy's package is not dispatchyard")
	}
	if err := checkRefs(m); err != nil {
		return nil, err
	}
	found := false
	for _, r := range m.Rules {
		if r.Head.Ref()[0].Value.Compare(ast.Var(choose)) != 0 {
			continue
		}
		if len(r.Head.Ref()) != 1 || r.Head.RuleKind() != ast.MultiValue {
			return nil, fmt.Errorf("line %d: choose is not a set: write \"choose contains OPTION if { ... }\"", r.Location.Row)
		}
		found = true
	}
	if !found {
		return nil, errors.New("the policy has no choose, the set of the options it chooses")
	}
	input, err := schemas()
	if err != nil {
		return nil, err
	}
	c := ast.NewCompiler().WithCapabilities(capabilities).WithSchemas(input).WithStrict(true)
	if c.Compile(map[string]*ast.Module{module: m}); c.Failed() {
		return nil, c.Errors
	}
	return decider{c}, nil
}

// checkRefs refuses the ways to read input or data in which a name that does
// not exist goes unseen: Rego takes it for undefined, and a "not" before it
// always holds.
func checkRefs(m *ast.Module) error {
	var err error
	check := func(r ast.Ref) bool {
		if err == nil {
			err = checkRef(r)
		}
		return err != nil
	}
	for _, i := range m.Imports {
		ast.WalkRefs(i, check)
	}
	for _, r := range m.Rules {
		ast.WalkRefs(r, check)
	}
	return err
}

func checkRef(r ast.Ref) error {
	named := func(i int) bool { _, ok := r[i].Value.(ast.String); return ok }
	switch {
	case r.HasPrefix(ast.DefaultRootRef):
		return fmt.Errorf("line %d: %s: use a rule by its own name, not by data", r[0].Location.Row, r)
	case !r.HasPrefix(ast.InputRootRef):
		return nil
	case len(r) == 1:
		return fmt.Errorf("line %d: name a field of input in place of all of it", r[0].Location.Row)
	case !named(1), len(r) > 3 && !named(3): // as in input.evidence[i].text
		return fmt.Errorf("line %d: %s: name the field", r[0].Location.Row, r)
	}
	return nil
}

type decider struct{ compiler *ast.Compiler }

// Decide implements policy.Decider. A function that fails, as on a number
// that is none, fails the policy: Rego would go on as if the rule it is in
// did not hold, and that rule may be what keeps an option out.
func (d decider) Decide(ctx context.Context, b *policyv1.Blocker) ([]string, error) {
	set, err := rego.New(rego.Compiler(d.compiler), rego.Query(pkg+"."+choose), rego.Input(about(b)), rego.StrictBuiltinErrors(true)).Eval(ctx)
	if err != nil {
		return nil, err
	}
	if len(set) != 1 || len(set[0].Expressions) != 1 {
		return nil, errors.New("choose has no value")
	}
	values, ok := set[0].Expressions[0].Value.([]any)
	if !ok {
		return nil, errors.New("choose is not a set")
	}
	chosen := make([]string, 0, len(values))
	for _, v := range values {
		s, ok := v.(string)
		if !ok {
			return nil, fmt.Errorf("choose holds %v, which is not a text", v)
		}
		chosen = append(chosen, s)
	}
	return chosen, nil
}

// about is a policy's input: the blocker.
func about(b *policyv1.Blocker) map[string]any {
	options := make([]any, 0, len(b.GetOptions()))
	for _, o := range b.GetOptions() {
		options = append(options, o)
	}
	evidence := make([]any, 0, len(b.GetEvidence()))
	for _, e := range b.GetEvidence() {
		evidence = append(evidence, map[string]any{"text": e.GetText(), "source": e.GetSource(), "seen_at": when(e.GetSeenAt())})
	}
	return map[string]any{
		"agent": b.GetAgent(), "kind": b.GetKind(), "repo": b.GetRepo(), "question": b.GetQuestion(), "holds_up": b.GetHoldsUp(),
		"options": options, "evidence": evidence, "raised_at": when(b.GetRaisedAt()),
	}
}

func when(t *timestamppb.Timestamp) string { return t.AsTime().UTC().Format(time.RFC3339) }
