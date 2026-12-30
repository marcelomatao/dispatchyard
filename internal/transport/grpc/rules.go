package grpctransport

import (
	"context"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	adminv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/admin/v1"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/identity/role"
	"github.com/marcelomatao/dispatchyard/internal/rules"
)

// ListRules lists a page of a customer's rules.
func (a *adminService) ListRules(ctx context.Context, req *adminv1.ListRulesRequest) (*adminv1.ListRulesResponse, error) {
	c, err := a.rulesOf(ctx, req.GetCustomerId())
	if err != nil {
		return nil, err
	}
	all, err := a.backend.Rules.List(ctx, c)
	if err != nil {
		return nil, statusOf(ctx, a.log, err)
	}
	msgs := make([]*adminv1.Rule, 0, len(all))
	for _, r := range all {
		msgs = append(msgs, &adminv1.Rule{Id: r.ID, InForce: ruleVersionMsg(r.InForce), Waiting: ruleVersionMsg(r.Waiting),
			Stopped: ruleVersionMsg(r.Dropped), Before: ruleVersionMsg(r.Before)})
	}
	rs, next, err := pageWithin(msgs, req.GetPageSize(), req.GetPageToken(), func(r *adminv1.Rule) int { return proto.Size(r) })
	if err != nil {
		return nil, err
	}
	return &adminv1.ListRulesResponse{Rules: rs, NextPageToken: next}, nil
}

// ProposeRules proposes rules, which wait for a person to confirm them.
func (a *adminService) ProposeRules(ctx context.Context, req *adminv1.ProposeRulesRequest) (*adminv1.ProposeRulesResponse, error) {
	c, err := a.rulesOf(ctx, req.GetCustomerId())
	if err != nil {
		return nil, err
	}
	switch n := len(req.GetRules()); {
	case n == 0:
		return nil, status.Error(codes.InvalidArgument, "rules is empty")
	case n > rules.MaxRules:
		return nil, status.Errorf(codes.InvalidArgument, "rules has %d rules, over %d", n, rules.MaxRules)
	}
	rs := make([]rules.Rule, 0, len(req.GetRules()))
	for _, r := range req.GetRules() {
		rule := rules.Rule{Kind: r.GetKind(), Repo: r.GetRepo(), Options: r.GetOptions(), Answer: r.GetAnswer(), Reason: r.GetReason()}
		if p := r.GetPolicy(); p != nil {
			rule.Policy = &rules.Policy{Language: p.GetLanguage(), Text: p.GetText()}
		}
		rs = append(rs, rule)
	}
	id, _ := role.FromContext(ctx)
	n, err := a.backend.Rules.Propose(ctx, id, c, rs)
	if err != nil {
		return nil, statusOf(ctx, a.log, err)
	}
	return &adminv1.ProposeRulesResponse{Proposed: int32(n)}, nil //nolint:gosec // at most MaxRules
}

// ConfirmRule puts the version of a rule that waits in force.
func (a *adminService) ConfirmRule(ctx context.Context, req *adminv1.DecideRuleRequest) (*adminv1.DecideRuleResponse, error) {
	return a.decideRule(ctx, req, Rules.Confirm)
}

// RejectRule drops the version of a rule that waits.
func (a *adminService) RejectRule(ctx context.Context, req *adminv1.DecideRuleRequest) (*adminv1.DecideRuleResponse, error) {
	return a.decideRule(ctx, req, Rules.Reject)
}

// RollBackRule puts a rule's version before the last one back in force.
func (a *adminService) RollBackRule(ctx context.Context, req *adminv1.DecideRuleRequest) (*adminv1.DecideRuleResponse, error) {
	return a.decideRule(ctx, req, Rules.Rollback)
}

// RemoveRule ends a rule.
func (a *adminService) RemoveRule(ctx context.Context, req *adminv1.DecideRuleRequest) (*adminv1.DecideRuleResponse, error) {
	return a.decideRule(ctx, req, Rules.Remove)
}

// decideRule records what the caller decided about the version of a rule
// that req names. The service checks that they may.
func (a *adminService) decideRule(ctx context.Context, req *adminv1.DecideRuleRequest,
	do func(Rules, context.Context, role.Identity, eventlog.CustomerID, string, int) error,
) (*adminv1.DecideRuleResponse, error) {
	c, err := a.rulesOf(ctx, req.GetCustomerId())
	if err != nil {
		return nil, err
	}
	id, _ := role.FromContext(ctx)
	if err := do(a.backend.Rules, ctx, id, c, req.GetRuleId(), int(req.GetVersion())); err != nil {
		return nil, statusOf(ctx, a.log, err)
	}
	return &adminv1.DecideRuleResponse{}, nil
}

// rulesOf returns the customer named id, once it is known and the broker
// keeps rules.
func (a *adminService) rulesOf(ctx context.Context, id string) (eventlog.CustomerID, error) {
	c, err := a.customerOf(ctx, id)
	if err != nil {
		return "", err
	}
	if a.backend.Rules == nil {
		return "", errUnavailable
	}
	return c, nil
}

func ruleVersionMsg(v *rules.Version) *adminv1.RuleVersion {
	if v == nil {
		return nil
	}
	r := &adminv1.RuleText{Kind: v.Rule.Kind, Repo: v.Rule.Repo, Options: v.Rule.Options, Answer: v.Rule.Answer, Reason: v.Rule.Reason}
	if p := v.Rule.Policy; p != nil {
		r.Policy = &adminv1.RulePolicy{Language: p.Language, Text: p.Text}
	}
	return &adminv1.RuleVersion{Version: int32(v.N), Rule: r, ProposedBy: v.ProposedBy, ProposeTime: timestamp(v.ProposedAt), //nolint:gosec // versions are counted one by one
		FromBlockerIds: v.Answers, ConfirmedBy: v.ConfirmedBy, ConfirmTime: timestamp(v.ConfirmedAt), OverruledAnswers: int32(v.Reversed)} //nolint:gosec // at most ReversalsToDrop
}
