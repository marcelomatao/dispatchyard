// Package cedar is the policy plugin for rules written in Cedar. A policy
// is asked once for each option of a blocker whether the agent may have it
// as the answer; the option is chosen when it is the only one permitted.
package cedar

import (
	"context"
	_ "embed" // the manifest
	"errors"
	"fmt"

	cedar "github.com/cedar-policy/cedar-go"
	"github.com/cedar-policy/cedar-go/x/exp/ast"
	"github.com/cedar-policy/cedar-go/x/exp/schema"
	"github.com/cedar-policy/cedar-go/x/exp/schema/validate"

	policyv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/plugin/policy/v1"
	"github.com/marcelomatao/dispatchyard/internal/plugins/policy"
)

// Manifest is the plugin's manifest, which its publisher signs with its
// program and ships beside it as PROGRAM.manifest.json.
//
//go:embed manifest.json
var Manifest []byte

// What a policy's request is made of: principal Agent::"NAME", action
// Action::"answer", resource Option::"TEXT".
const (
	agent, action, option = "Agent", "Action", "Option"
	answer                = "answer"
)

// schemaText is what every request holds, as a Cedar schema. A policy that asks
// for anything else is refused when it is put in: Cedar takes most such slips
// for something that never matches, and a forbid with one would forbid nothing.
//
//go:embed schema.cedarschema
var schemaText []byte

func checker() (*validate.Validator, error) {
	var s schema.Schema
	if err := s.UnmarshalCedar(schemaText); err != nil {
		return nil, err
	}
	r, err := s.Resolve()
	if err != nil {
		return nil, err
	}
	return validate.New(r), nil
}

// Main is the plugin's program. A policy of a few thousand terms can take
// seconds to read, so each call has a process of its own.
func Main() { policy.MainApart(Manifest, language{}) }

type language struct{}

// Parse implements policy.Language.
func (language) Parse(_ context.Context, text string) (policy.Decider, error) {
	set, err := cedar.NewPolicySetFromBytes("policy", []byte(text))
	if err != nil {
		return nil, err
	}
	requests, err := checker()
	if err != nil {
		return nil, err
	}
	permits := false
	for _, p := range set.All() {
		permits = permits || p.Effect() == cedar.Permit
		if err := requests.Policy("", (*ast.Policy)(p.AST())); err != nil {
			return nil, fmt.Errorf("line %d: %w", p.Position().Line, err)
		}
	}
	if !permits {
		return nil, errors.New("the policy permits nothing")
	}
	return decider{set}, nil
}

type decider struct{ set *cedar.PolicySet }

// Decide implements policy.Decider. A policy that fails is no choice even
// where the others permit one: the one that failed may have forbidden it.
func (d decider) Decide(ctx context.Context, b *policyv1.Blocker) ([]string, error) {
	req := cedar.Request{
		Principal: cedar.NewEntityUID(agent, cedar.String(b.GetAgent())),
		Action:    cedar.NewEntityUID(action, answer),
		Context:   about(b),
	}
	var chosen []string
	for _, o := range b.GetOptions() {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		req.Resource = cedar.NewEntityUID(option, cedar.String(o))
		decision, diag := cedar.Authorize(d.set, nil, req)
		if len(diag.Errors) > 0 {
			e := diag.Errors[0]
			return nil, fmt.Errorf("line %d: %s", e.Position.Line, e.Message)
		}
		if decision == cedar.Allow {
			chosen = append(chosen, o)
		}
	}
	return chosen, nil
}

// about is a request's context: the blocker but for its agent and the option
// asked about.
func about(b *policyv1.Blocker) cedar.Record {
	options := make([]cedar.Value, 0, len(b.GetOptions()))
	for _, o := range b.GetOptions() {
		options = append(options, cedar.String(o))
	}
	evidence := make([]cedar.Value, 0, len(b.GetEvidence()))
	for _, e := range b.GetEvidence() {
		evidence = append(evidence, cedar.NewRecord(cedar.RecordMap{
			"text": cedar.String(e.GetText()), "source": cedar.String(e.GetSource()),
			"seen_at": cedar.NewDatetime(e.GetSeenAt().AsTime()),
		}))
	}
	return cedar.NewRecord(cedar.RecordMap{
		"kind": cedar.String(b.GetKind()), "repo": cedar.String(b.GetRepo()),
		"question": cedar.String(b.GetQuestion()), "holds_up": cedar.String(b.GetHoldsUp()),
		"options": cedar.NewSet(options...), "evidence": cedar.NewSet(evidence...),
		"raised_at": cedar.NewDatetime(b.GetRaisedAt().AsTime()),
	})
}
