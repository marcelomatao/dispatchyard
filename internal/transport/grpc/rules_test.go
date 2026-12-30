package grpctransport

import (
	"fmt"
	"slices"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	adminv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/admin/v1"
	"github.com/marcelomatao/dispatchyard/internal/identity/role"
	"github.com/marcelomatao/dispatchyard/internal/rules"
	"github.com/marcelomatao/dispatchyard/internal/store/memory"
)

func ruleText(answer string) *adminv1.RuleText {
	return &adminv1.RuleText{Kind: "retry-flaky-test", Repo: "acme/shop", Options: []string{"retry", "stop"}, Answer: answer, Reason: "It is cheap."}
}

func TestRules(t *testing.T) {
	w := newWorld(t)
	w.backend.Rules = rules.NewService(memory.New(), w.keys, rules.Options{Clock: w.clock.Now})
	signedIn := anOperator.WithSignIn(role.SignIn{Method: role.SignInOIDC, Issuer: "https://id.example.test", Subject: "ana", At: callNow})
	operator, admin := startAdmin(t, signedIn, w.backend), startAdmin(t, anAdmin, w.backend)
	propose := func(answer string) {
		t.Helper()
		r, err := admin.ProposeRules(t.Context(), &adminv1.ProposeRulesRequest{CustomerId: "local", Rules: []*adminv1.RuleText{ruleText(answer)}})
		if err != nil || r.GetProposed() != 1 {
			t.Fatalf("ProposeRules = %v, %v", r, err)
		}
	}
	now := func() *adminv1.Rule {
		t.Helper()
		l, err := operator.ListRules(t.Context(), &adminv1.ListRulesRequest{CustomerId: "local"})
		if err != nil || len(l.GetRules()) > 1 {
			t.Fatalf("ListRules = %v, %v", l, err)
		}
		if len(l.GetRules()) == 0 {
			return nil
		}
		return l.GetRules()[0]
	}

	propose("retry")
	r := now()
	v := r.GetWaiting()
	if v.GetVersion() != 1 || v.GetProposedBy() != anAdmin.Name || !v.GetProposeTime().AsTime().Equal(callNow) || v.GetConfirmTime() != nil || r.GetInForce() != nil ||
		v.GetRule().GetKind() != "retry-flaky-test" || v.GetRule().GetRepo() != "acme/shop" || v.GetRule().GetAnswer() != "retry" ||
		v.GetRule().GetReason() != "It is cheap." || !slices.Equal(v.GetRule().GetOptions(), []string{"retry", "stop"}) {
		t.Errorf("a proposed rule = %v", r)
	}
	first := &adminv1.DecideRuleRequest{CustomerId: "local", RuleId: r.GetId(), Version: 1}
	if _, err := admin.ConfirmRule(t.Context(), first); status.Code(err) != codes.PermissionDenied {
		t.Errorf("ConfirmRule as an admin = %v, want PermissionDenied", err)
	}
	if _, err := startAdmin(t, anOperator, w.backend).ConfirmRule(t.Context(), first); status.Code(err) != codes.Unauthenticated {
		t.Errorf("ConfirmRule with no known sign-in = %v, want Unauthenticated", err)
	}
	if _, err := operator.ConfirmRule(t.Context(), first); err != nil {
		t.Fatal(err)
	}
	if v := now().GetInForce(); v.GetVersion() != 1 || v.GetConfirmedBy() != anOperator.Name || !v.GetConfirmTime().AsTime().Equal(callNow) {
		t.Errorf("a confirmed rule = %v", v)
	}
	if _, err := operator.ConfirmRule(t.Context(), first); status.Code(err) != codes.FailedPrecondition {
		t.Errorf("ConfirmRule again = %v, want FailedPrecondition", err)
	}

	propose("stop")
	second := &adminv1.DecideRuleRequest{CustomerId: "local", RuleId: r.GetId(), Version: 2}
	if _, err := admin.RejectRule(t.Context(), second); err != nil || now().GetWaiting() != nil {
		t.Errorf("RejectRule = %v, and then %v", err, now())
	}
	propose("stop")
	third := &adminv1.DecideRuleRequest{CustomerId: "local", RuleId: r.GetId(), Version: now().GetWaiting().GetVersion()}
	if _, err := operator.ConfirmRule(t.Context(), third); err != nil || now().GetBefore().GetRule().GetAnswer() != "retry" {
		t.Errorf("ConfirmRule of a new version = %v, and then %v", err, now())
	}
	if _, err := operator.RollBackRule(t.Context(), third); err != nil || now().GetInForce().GetRule().GetAnswer() != "retry" {
		t.Errorf("RollBackRule = %v, and then %v", err, now())
	}
	last := &adminv1.DecideRuleRequest{CustomerId: "local", RuleId: r.GetId(), Version: now().GetInForce().GetVersion()}
	if _, err := admin.RemoveRule(t.Context(), last); err != nil || now() != nil {
		t.Errorf("RemoveRule = %v, and then %v", err, now())
	}
}

func TestRulesRefusals(t *testing.T) {
	w := newWorld(t)
	none := startAdmin(t, anAdmin, w.backend)
	if _, err := none.ListRules(t.Context(), &adminv1.ListRulesRequest{CustomerId: "local"}); status.Code(err) != codes.Unavailable {
		t.Errorf("ListRules with no rules kept = %v, want Unavailable", err)
	}
	w.backend.Rules = rules.NewService(memory.New(), w.keys, rules.Options{Clock: w.clock.Now})
	client := startAdmin(t, anAdmin, w.backend)
	policy := ruleText("")
	policy.Policy = &adminv1.RulePolicy{Language: "cedar", Text: "permit(principal, action, resource);"}
	var tooMany []*adminv1.RuleText
	for i := range rules.MaxRules + 1 {
		r := ruleText("retry")
		r.Repo = fmt.Sprintf("acme/shop-%d", i)
		tooMany = append(tooMany, r)
	}
	if n, err := client.ProposeRules(t.Context(), &adminv1.ProposeRulesRequest{CustomerId: "local", Rules: tooMany[1:]}); err != nil || int(n.GetProposed()) != rules.MaxRules {
		t.Errorf("ProposeRules of %d rules = %v, %v", rules.MaxRules, n, err)
	}
	for name, tc := range map[string]struct {
		customer string
		rules    []*adminv1.RuleText
		want     codes.Code
	}{
		"no rules":                  {"local", nil, codes.InvalidArgument},
		"an answer not offered":     {"local", []*adminv1.RuleText{ruleText("launch")}, codes.InvalidArgument},
		"two for one kind":          {"local", []*adminv1.RuleText{ruleText("retry"), ruleText("stop")}, codes.InvalidArgument},
		"too many":                  {"local", tooMany, codes.InvalidArgument},
		"a language with no plugin": {"local", []*adminv1.RuleText{policy}, codes.InvalidArgument},
		"an unknown customer":       {"globex", []*adminv1.RuleText{ruleText("retry")}, codes.NotFound},
	} {
		_, err := client.ProposeRules(t.Context(), &adminv1.ProposeRulesRequest{CustomerId: tc.customer, Rules: tc.rules})
		if status.Code(err) != tc.want {
			t.Errorf("%s: ProposeRules = %v, want %v", name, err, tc.want)
		}
	}
	if _, err := client.RejectRule(t.Context(), &adminv1.DecideRuleRequest{CustomerId: "local", RuleId: "nope", Version: 1}); status.Code(err) != codes.NotFound {
		t.Errorf("RejectRule of no rule = %v, want NotFound", err)
	}
	viewer := startAdmin(t, aViewer, w.backend)
	if _, err := viewer.ProposeRules(t.Context(), &adminv1.ProposeRulesRequest{CustomerId: "local", Rules: []*adminv1.RuleText{ruleText("retry")}}); status.Code(err) != codes.PermissionDenied {
		t.Errorf("ProposeRules as a viewer = %v, want PermissionDenied", err)
	}
}
