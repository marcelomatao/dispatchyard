package rules_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"google.golang.org/grpc"

	policyv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/plugin/policy/v1"
	"github.com/marcelomatao/dispatchyard/internal/rules"
)

// toy is a policy plugin whose language has one-line policies: the option to
// choose, "" for none, "bad" for one that is refused, and "fails" and "down"
// for one that fails on every blocker and one whose plugin is gone.
type toy struct{ asked []*policyv1.Blocker }

func (*toy) Check(_ context.Context, r *policyv1.CheckRequest, _ ...grpc.CallOption) (*policyv1.CheckResponse, error) {
	switch r.GetPolicy() {
	case "bad":
		return &policyv1.CheckResponse{Problem: "line 1: " + strings.Repeat("x", 5000)}, nil
	case "gone":
		return nil, errors.New("no plugin")
	}
	return &policyv1.CheckResponse{}, nil
}

func (p *toy) Decide(_ context.Context, r *policyv1.DecideRequest, _ ...grpc.CallOption) (*policyv1.DecideResponse, error) {
	p.asked = append(p.asked, r.GetBlocker())
	switch r.GetPolicy() {
	case "none":
		return &policyv1.DecideResponse{}, nil
	case "fails":
		return &policyv1.DecideResponse{Problem: "divided by zero"}, nil
	case "down":
		return nil, errors.New("connection refused")
	}
	return &policyv1.DecideResponse{Option: r.GetPolicy()}, nil
}

func withPolicy(text string) rules.Rule {
	r := retry
	r.Answer, r.Policy = "", &rules.Policy{Language: "toy", Text: text}
	return r
}

// A rule's policy chooses its answer for each blocker, held to the options
// the blocker offers. What it does not choose waits.
func TestAPolicyChoosesTheAnswer(t *testing.T) {
	for text, want := range map[string]struct {
		option string
		fails  bool
	}{
		"stop": {option: "stop"}, "none": {}, "rm -rf": {fails: true}, "fails": {fails: true}, "down": {fails: true},
	} {
		plugin := &toy{}
		b := newBrokerWith(t, rules.Policies{"toy": plugin})
		b.confirm(t, "acme", withPolicy(text))
		bl := b.raise(t, "acme", nil)
		answered, err := b.byRule.Answer(t.Context(), bl)
		if answered != (want.option != "") || (err != nil) != want.fails {
			t.Errorf("%q: answered %v, %v", text, answered, err)
		}
		if covered, err := b.byRule.Covers(t.Context(), bl); err != nil || !covered {
			t.Errorf("%q: covers %v, %v", text, covered, err)
		}
		if len(plugin.asked) != 1 || plugin.asked[0].GetAgent() != "build-bot" || plugin.asked[0].GetQuestion() != bl.Question ||
			len(plugin.asked[0].GetEvidence()) != len(bl.Evidence) || !plugin.asked[0].GetRaisedAt().AsTime().Equal(bl.RaisedAt) {
			t.Errorf("%q: the plugin was given %v", text, plugin.asked)
		}
		if want.option == "" {
			continue
		}
		rec, err := b.answers.Recorded(t.Context(), "acme", bl.ID)
		if err != nil || rec.Answer.Option != want.option || rec.Reason != retry.Reason {
			t.Errorf("%q: recorded %+v, %v", text, rec, err)
		}
	}
}

// A sweep passes over a blocker that a policy failed on, and tries again one
// whose plugin was away.
func TestSweepWithPolicies(t *testing.T) {
	for text, want := range map[string]int{"fails": 1, "down": 2} {
		plugin := &toy{}
		b := newBrokerWith(t, rules.Policies{"toy": plugin})
		b.confirm(t, "acme", withPolicy(text))
		b.raise(t, "acme", nil)
		for range 2 {
			_, err := b.byRule.Sweep(t.Context(), "acme")
			if (err != nil) != (text == "down") {
				t.Errorf("%q: %v", text, err)
			}
		}
		if len(plugin.asked) != want {
			t.Errorf("%q: the plugin was asked %d times, want %d", text, len(plugin.asked), want)
		}
	}
}

// A policy is refused before anyone is asked to confirm it: by its form, or
// by its plugin.
func TestProposeChecksPolicies(t *testing.T) {
	b := newBrokerWith(t, rules.Policies{"toy": &toy{}})
	other := withPolicy("stop")
	other.Policy.Language = "klingon"
	both := withPolicy("stop")
	both.Answer = "stop"
	for name, c := range map[string]struct {
		r    rules.Rule
		says string
	}{
		"refused by its plugin": {withPolicy("bad"), "line 1: xxx"},
		"no such language":      {other, `no policy plugin for "klingon"`},
		"an answer too":         {both, "both an answer and a policy"},
		"no text":               {withPolicy(" "), "has no text"},
		"too long":              {withPolicy(strings.Repeat("x", rules.MaxPolicyLen+1)), "over 20000 characters"},
		"no language":           {rules.Rule{Kind: "k", Repo: "r", Options: []string{"a", "b"}, Policy: &rules.Policy{Text: "x"}}, "names no language"},
	} {
		_, err := b.rules.Propose(t.Context(), operator, "acme", []rules.Rule{c.r})
		if !errors.Is(err, rules.ErrInvalid) || !strings.Contains(err.Error(), c.says) || len(err.Error()) > 1200 {
			t.Errorf("%s: %.200v, want ErrInvalid with %q", name, err, c.says)
		}
	}
	if _, err := b.rules.Propose(t.Context(), operator, "acme", []rules.Rule{withPolicy("gone")}); err == nil || errors.Is(err, rules.ErrInvalid) {
		t.Errorf("a plugin that does not answer: %v", err)
	}
	if have, err := b.rules.List(t.Context(), "acme"); err != nil || len(have) != 0 {
		t.Errorf("recorded %+v, %v", have, err)
	}
	if withPolicy("a").Equal(withPolicy("b")) || !withPolicy("a").Equal(withPolicy("a")) || withPolicy("a").Equal(retry) {
		t.Error("Equal does not compare policies")
	}
	file := `{"rules":[{"kind":"k","repo":"r","options":["a","b"],"policy":{"language":"toy","text":"a"}}]}`
	if rs, err := rules.ParseFile([]byte(file)); err != nil || rs[0].Policy == nil || rs[0].Policy.Text != "a" {
		t.Errorf("a rule file with a policy: %+v, %v", rs, err)
	}
}
