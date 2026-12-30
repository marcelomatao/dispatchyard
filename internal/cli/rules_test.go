package cli

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	adminv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/admin/v1"
)

func (f *fakeAdmin) ListRules(ctx context.Context, req *adminv1.ListRulesRequest) (*adminv1.ListRulesResponse, error) {
	if err := f.record(ctx, req.GetCustomerId()); err != nil {
		return nil, err
	}
	return onePage(f.rules, req.GetPageToken(), func(page []*adminv1.Rule, next string) *adminv1.ListRulesResponse {
		return &adminv1.ListRulesResponse{Rules: page, NextPageToken: next}
	})
}

func (f *fakeAdmin) ProposeRules(ctx context.Context, req *adminv1.ProposeRulesRequest) (*adminv1.ProposeRulesResponse, error) {
	f.mu.Lock()
	f.proposed = req.GetRules()
	f.mu.Unlock()
	return &adminv1.ProposeRulesResponse{Proposed: 1}, f.record(ctx, req.GetCustomerId())
}

func (f *fakeAdmin) decided(ctx context.Context, what string, req *adminv1.DecideRuleRequest) (*adminv1.DecideRuleResponse, error) {
	if err := f.record(ctx, req.GetCustomerId()); err != nil {
		return nil, err
	}
	if req.GetVersion() != 2 {
		return nil, status.Error(codes.FailedPrecondition, "rules: that version of the rule does not wait to be confirmed")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.decisions = append(f.decisions, what+" "+req.GetRuleId())
	return &adminv1.DecideRuleResponse{}, nil
}

func (f *fakeAdmin) ConfirmRule(ctx context.Context, req *adminv1.DecideRuleRequest) (*adminv1.DecideRuleResponse, error) {
	return f.decided(ctx, "confirm", req)
}

func (f *fakeAdmin) RejectRule(ctx context.Context, req *adminv1.DecideRuleRequest) (*adminv1.DecideRuleResponse, error) {
	return f.decided(ctx, "reject", req)
}

func (f *fakeAdmin) RollBackRule(ctx context.Context, req *adminv1.DecideRuleRequest) (*adminv1.DecideRuleResponse, error) {
	return f.decided(ctx, "rollback", req)
}

func (f *fakeAdmin) RemoveRule(ctx context.Context, req *adminv1.DecideRuleRequest) (*adminv1.DecideRuleResponse, error) {
	return f.decided(ctx, "remove", req)
}

func someRules() []*adminv1.Rule {
	at := timestamppb.New(raisedAt)
	text := func(answer string) *adminv1.RuleText {
		return &adminv1.RuleText{Kind: "retry-flaky-test", Repo: "acme/shop", Options: []string{"retry", "stop"}, Answer: answer}
	}
	policy := text("")
	policy.Policy = &adminv1.RulePolicy{Language: "cedar", Text: "permit(principal,\n  action, resource);\x1b[2J"}
	return []*adminv1.Rule{
		{Id: "rule_1", InForce: &adminv1.RuleVersion{Version: 1, Rule: text("retry"), ProposedBy: "adam@example.test", ProposeTime: at, ConfirmedBy: "ana@example.test", ConfirmTime: at},
			Waiting: &adminv1.RuleVersion{Version: 2, Rule: text("stop"), ProposeTime: at, FromBlockerIds: []string{"blk_1", "blk_2", "blk_3"}}},
		{Id: "rule_2", Waiting: &adminv1.RuleVersion{Version: 1, Rule: policy, ProposedBy: "adam@example.test", ProposeTime: at}},
	}
}

func TestRulesListAndShow(t *testing.T) {
	sock := serveSocket(t, &fakeAdmin{rules: someRules()})
	code, out, errOut := runCLI(t, "rules", "list", "--socket", sock)
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if code != 0 || len(lines) != 4 {
		t.Fatalf("rules list = %d, %q, %q", code, out, errOut)
	}
	for i, want := range []string{"ID VERSION STATE KIND REPO ANSWER", "rule_1 1 in force retry-flaky-test acme/shop retry",
		"rule_1 2 waiting retry-flaky-test acme/shop stop", "rule_2 1 waiting retry-flaky-test acme/shop by its cedar policy"} {
		if got := strings.Join(strings.Fields(lines[i]), " "); got != want {
			t.Errorf("line %d = %q, want %q", i, got, want)
		}
	}
	code, out, _ = runCLI(t, "rules", "show", "rule_1", "--socket", sock)
	for _, want := range []string{"Version 1, in force:", "Version 2, waiting:", "by ana@example.test", "the broker, from the answers to blk_1, blk_2, blk_3"} {
		if code != 0 || !strings.Contains(out, want) {
			t.Errorf("rules show = %d, %q; it lacks %q", code, out, want)
		}
	}
	code, out, _ = runCLI(t, "rules", "show", "rule_2", "--socket", sock)
	if code != 0 || !strings.Contains(out, "    permit(principal,\n      action, resource);") || strings.Contains(out, "\x1b") {
		t.Errorf("rules show of a policy = %d, %q", code, out)
	}
	if code, _, errOut = runCLI(t, "rules", "show", "rule_9", "--socket", sock); code != 1 || !strings.Contains(errOut, "no rule rule_9") {
		t.Errorf("rules show of none = %d, %q", code, errOut)
	}
	if code, out, _ = runCLI(t, "rules", "list", "--json", "--socket", sock); code != 0 || !strings.Contains(out, `"waiting"`) {
		t.Errorf("rules list --json = %d, %q", code, out)
	}
}

func TestRulesPropose(t *testing.T) {
	f := &fakeAdmin{}
	sock := serveSocket(t, f)
	file := filepath.Join(t.TempDir(), "rules.json")
	write := func(s string) {
		if err := os.WriteFile(file, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(`{"rules":[{"kind":"a","repo":"r","options":["x","y"],"answer":"x","reason":"cheap"},
		{"kind":"b","repo":"r","options":["x","y"],"policy":{"language":"cedar","text":"permit(principal, action, resource);"}}]}`)
	code, out, errOut := runCLI(t, "rules", "propose", file, "--socket", sock)
	if code != 0 || !strings.Contains(out, "1 of 2 rules now wait") {
		t.Fatalf("rules propose = %d, %q, %q", code, out, errOut)
	}
	if p := f.proposed; len(p) != 2 || p[0].GetAnswer() != "x" || p[0].GetReason() != "cheap" || p[0].GetPolicy() != nil ||
		p[1].GetPolicy().GetLanguage() != "cedar" || p[1].GetPolicy().GetText() == "" {
		t.Errorf("proposed %v", f.proposed)
	}
	f.proposed = nil
	write(`{"rules":[{"kind":"a","repo":"r","options":["x","y"],"anwser":"x"}]}`)
	if code, _, errOut = runCLI(t, "rules", "propose", file, "--socket", sock); code != 1 || !strings.Contains(errOut, "anwser") || f.proposed != nil {
		t.Errorf("rules propose of a bad file = %d, %q, proposed %v", code, errOut, f.proposed)
	}
	if code, _, _ = runCLI(t, "rules", "propose", file+".gone", "--socket", sock); code != 1 {
		t.Errorf("rules propose of no file = %d", code)
	}
}

func TestRulesDecisions(t *testing.T) {
	f := &fakeAdmin{}
	sock := serveSocket(t, f)
	for _, what := range []string{"confirm", "reject", "rollback", "remove"} {
		if code, out, errOut := runCLI(t, "rules", what, "rule_1", "--version", "2", "--socket", sock); code != 0 || !strings.Contains(out, "version 2 of rule rule_1") {
			t.Errorf("rules %s = %d, %q, %q", what, code, out, errOut)
		}
		if code, _, errOut := runCLI(t, "rules", what, "rule_1", "--version", "1", "--socket", sock); code != 1 || !strings.Contains(errOut, "does not wait") {
			t.Errorf("rules %s of an old version = %d, %q", what, code, errOut)
		}
		if code, _, errOut := runCLI(t, "rules", what, "rule_1", "--socket", sock); code != 2 || !strings.Contains(errOut, "--version") {
			t.Errorf("rules %s without a version = %d, %q", what, code, errOut)
		}
	}
	if got := strings.Join(f.decisions, ","); got != "confirm rule_1,reject rule_1,rollback rule_1,remove rule_1" {
		t.Errorf("the decisions were %s", got)
	}
}
