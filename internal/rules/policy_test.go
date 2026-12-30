package rules_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	policyv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/plugin/policy/v1"
	"github.com/marcelomatao/dispatchyard/internal/blocker"
	"github.com/marcelomatao/dispatchyard/internal/rules"
)

// toy is a policy plugin whose language has one-line policies: the option to
// choose, "" for none, "bad" for one that Check refuses, "refused" for one
// that Decide refuses, and "fails" and "down" for one that fails on every
// blocker and one whose plugin is gone. What goes wrong quotes the question.
// "slow" takes slowly to choose nothing, and "hangs" never answers.
type toy struct{ asked []*policyv1.Blocker }

const slowly = 1900 * time.Millisecond

func (*toy) Check(ctx context.Context, r *policyv1.CheckRequest, _ ...grpc.CallOption) (*policyv1.CheckResponse, error) {
	switch r.GetPolicy() {
	case "bad":
		return &policyv1.CheckResponse{Problem: "line 1: " + strings.Repeat("x", 5000)}, nil
	case "hangs at once":
		<-ctx.Done()
		return nil, status.FromContextError(ctx.Err()).Err()
	case "gone":
		return nil, status.Error(codes.Unavailable, "no plugin for "+r.GetPolicy())
	}
	return &policyv1.CheckResponse{}, nil
}

func (p *toy) Decide(ctx context.Context, r *policyv1.DecideRequest, _ ...grpc.CallOption) (*policyv1.DecideResponse, error) {
	p.asked = append(p.asked, r.GetBlocker())
	switch r.GetPolicy() {
	case "hangs":
		<-ctx.Done()
		return nil, status.FromContextError(ctx.Err()).Err()
	case "slow":
		time.Sleep(slowly)
		return &policyv1.DecideResponse{}, nil
	case "none":
		return &policyv1.DecideResponse{}, nil
	case "fails":
		return &policyv1.DecideResponse{Problem: "divided by zero: " + r.GetBlocker().GetQuestion()}, nil
	case "refused":
		return nil, status.Error(codes.InvalidArgument, "not a policy for: "+r.GetBlocker().GetQuestion())
	case "down":
		return nil, status.Error(codes.Unavailable, "not sent: "+r.GetBlocker().GetQuestion())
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
		"stop": {option: "stop"}, "none": {}, "rm -rf": {fails: true}, "fails": {fails: true}, "refused": {fails: true}, "down": {fails: true},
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
		if ok, err := b.byRule.AnswerWithoutPolicy(t.Context(), bl); ok || err != nil {
			t.Errorf("%q: with no policy asked, answered %v, %v", text, ok, err)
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

// The error of a policy that did not decide, which is logged, says which
// plugin and its code, and nothing that the plugin wrote.
func TestPolicyErrorsHoldNoneOfThePluginsWords(t *testing.T) {
	b := newBrokerWith(t, rules.Policies{"toy": &toy{}})
	for text, says := range map[string]string{"fails": "failed on this blocker", "refused": "InvalidArgument", "down": "Unavailable"} {
		b.confirm(t, "acme", withPolicy(text))
		bl := b.raise(t, "acme", nil)
		_, err := b.byRule.Answer(t.Context(), bl)
		if err == nil || !strings.Contains(err.Error(), says) || !strings.Contains(err.Error(), "the toy policy plugin") {
			t.Errorf("%q: %v, want it to say %q and which plugin", text, err, says)
			continue
		}
		for _, theirs := range []string{bl.Question, "divided", "not a policy for", "not sent"} {
			if strings.Contains(err.Error(), theirs) {
				t.Errorf("%q: %v holds %q", text, err, theirs)
			}
		}
	}
	_, err := b.rules.Propose(t.Context(), operator, "acme", []rules.Rule{withPolicy("gone")})
	if err == nil || !strings.Contains(err.Error(), "Unavailable") || strings.Contains(err.Error(), "no plugin for") {
		t.Errorf("a check that got no answer: %v", err)
	}
}

// A sweep passes over a blocker that a policy failed on, or that its plugin
// refused, and tries again one whose plugin was away.
func TestSweepWithPolicies(t *testing.T) {
	for text, want := range map[string]int{"fails": 1, "refused": 1, "down": 2} {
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

// A call to a policy plugin has two seconds.
func TestACallToAPolicyHasALimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newBrokerWith(t, rules.Policies{"toy": &toy{}})
		b.confirm(t, "acme", withPolicy("hangs"))
		bl := b.raise(t, "acme", nil)
		start := time.Now()
		if ok, err := b.byRule.Answer(t.Context(), bl); ok || err == nil || time.Since(start) != 2*time.Second {
			t.Errorf("Answer = %v, %v after %v", ok, err, time.Since(start))
		}
		start = time.Now()
		_, err := b.rules.Propose(t.Context(), operator, "acme", []rules.Rule{withPolicy("hangs at once")})
		if err == nil || errors.Is(err, rules.ErrInvalid) || time.Since(start) != 2*time.Second {
			t.Errorf("Propose = %v after %v", err, time.Since(start))
		}
	})
}

// A sweep asks a plugin that did not answer nothing more, and the next one
// begins with the customers whose blockers failed least.
func TestSweepWaitsOnceForAPluginThatDoesNotAnswer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		plugin := &toy{}
		b := newBrokerWith(t, rules.Policies{"toy": plugin})
		b.confirm(t, "acme", withPolicy("hangs"))
		b.confirm(t, "globex", withPolicy("stop"))
		for range 3 {
			b.raise(t, "acme", nil)
		}
		theirs := b.raise(t, "globex", nil)
		site := retry
		site.Repo = "acme/site"
		b.confirm(t, "acme", site)
		plain := b.raise(t, "acme", func(in *blocker.Input) { in.Repo = &site.Repo })
		for i, want := range []struct{ answered, asked int }{{1, 1}, {1, 3}, {0, 4}} {
			start := time.Now()
			n, err := b.byRule.Sweep(t.Context(), "acme", "globex")
			if n != want.answered || err == nil || len(plugin.asked) != want.asked || time.Since(start) != 2*time.Second {
				t.Errorf("sweep %d answered %d in %v, with %d calls so far, %v; want %+v", i+1, n, time.Since(start), len(plugin.asked), err, want)
			}
		}
		asked := map[string]bool{}
		for _, bl := range plugin.asked {
			asked[bl.GetQuestion()] = true
		}
		if len(asked) != 4 {
			t.Errorf("the plugin was asked %d questions, want each of the 4 once", len(asked))
		}
		for _, bl := range []blocker.Blocker{theirs, plain} {
			if _, ok := b.answered(t, bl); !ok {
				t.Errorf("%s's %s was not answered", bl.Customer, bl.Question)
			}
		}
	})
}

// Policies that take long get three seconds of a sweep, and the next one goes
// on from there.
func TestASweepsTimeOnPoliciesIsBounded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		plugin := &toy{}
		b := newBrokerWith(t, rules.Policies{"toy": plugin})
		b.confirm(t, "acme", withPolicy("slow"))
		for range 5 {
			b.raise(t, "acme", nil)
		}
		for i, want := range []int{2, 4, 5, 5} {
			start := time.Now()
			if n, err := b.byRule.Sweep(t.Context(), "acme"); n != 0 || err != nil || len(plugin.asked) != want || time.Since(start) > 2*slowly {
				t.Errorf("sweep %d: %d, %v in %v, with %d calls so far, want %d", i+1, n, err, time.Since(start), len(plugin.asked), want)
			}
		}
	})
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
		"a format character":    {withPolicy("stop\u2066"), "holds a control or format character"},
		"a control character":   {withPolicy("stop\x1b"), "holds a control or format character"},
		"a line's false end":    {withPolicy("agent == \"evil\r-bot\""), "carriage return"},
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
	if err := withPolicy("a {\r\n\tb: \"é 日本\"\n}").Check(); err != nil {
		t.Errorf("a policy with lines and tabs: %v", err)
	}
	if withPolicy("a").Equal(withPolicy("b")) || !withPolicy("a").Equal(withPolicy("a")) || withPolicy("a").Equal(retry) {
		t.Error("Equal does not compare policies")
	}
	file := `{"rules":[{"kind":"k","repo":"r","options":["a","b"],"policy":{"language":"toy","text":"a"}}]}`
	if rs, err := rules.ParseFile([]byte(file)); err != nil || rs[0].Policy == nil || rs[0].Policy.Text != "a" {
		t.Errorf("a rule file with a policy: %+v, %v", rs, err)
	}
}
