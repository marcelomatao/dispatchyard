package contract

import (
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/protobuf/types/known/timestamppb"

	policyv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/plugin/policy/v1"
)

// PolicyTexts are policies in a plugin's language, for its suite.
type PolicyTexts struct {
	// OnlyBuildBot chooses "retry" for agent build-bot's blockers of kind
	// "retry-flaky-test", and nothing for any other.
	OnlyBuildBot string
	// Both allows, or chooses, every option.
	Both string
	// Foreign chooses "launch", whatever the blocker offers; empty when
	// the language can only choose among the options.
	Foreign string
	// Broken is not a policy in the language.
	Broken string
}

// Policy checks the policy protocol's promises against a plugin with texts:
//   - Check passes a policy that Decide can use, and says what is wrong with
//     one that it cannot;
//   - Decide chooses by the policy it is given with the blocker, one of the
//     blocker's options, or none when the policy chooses none or several;
//   - the same request gets the same answer, and one call leaves nothing
//     behind for the next;
//   - a policy Check would refuse, and a blocker with no options, are
//     InvalidArgument.
func Policy(t *testing.T, conn grpc.ClientConnInterface, texts PolicyTexts) {
	t.Helper()
	describes(t, conn, "policy")
	c := policyv1.NewPolicyClient(conn)
	for _, text := range []string{texts.OnlyBuildBot, texts.Both} {
		if r, err := c.Check(ctx(t), &policyv1.CheckRequest{Policy: text}); err != nil || r.GetProblem() != "" {
			t.Errorf("Check of a policy = %v, %v; want no problem", r, err)
		}
	}
	for _, text := range []string{texts.Broken, ""} {
		if r, err := c.Check(ctx(t), &policyv1.CheckRequest{Policy: text}); err != nil || r.GetProblem() == "" {
			t.Errorf("Check of %q = %v, %v; want what is wrong with it", text, r, err)
		}
	}
	decide := func(text, agent, kind string, options ...string) (*policyv1.DecideResponse, error) {
		at := timestamppb.Now()
		return c.Decide(ctx(t), &policyv1.DecideRequest{Policy: text, Blocker: &policyv1.Blocker{Agent: agent, Kind: kind, Repo: "acme/shop",
			Question: "Run it again?", HoldsUp: "the merge", Options: options, RaisedAt: at,
			Evidence: []*policyv1.Evidence{{Text: "it failed once", Source: "ci", SeenAt: at}}}})
	}
	const kind = "retry-flaky-test"
	for range 2 { // the second time with nothing left of the first
		for name, tc := range map[string]struct {
			text, agent, kind string
			options           []string
			want              string
		}{
			"its agent and kind": {texts.OnlyBuildBot, "build-bot", kind, []string{"retry", "stop"}, "retry"},
			"another order":      {texts.OnlyBuildBot, "build-bot", kind, []string{"stop", "retry"}, "retry"},
			"another agent":      {texts.OnlyBuildBot, "other-bot", kind, []string{"retry", "stop"}, ""},
			"another kind":       {texts.OnlyBuildBot, "build-bot", "delete-data", []string{"retry", "stop"}, ""},
			"every option":       {texts.Both, "build-bot", kind, []string{"retry", "stop"}, ""},
		} {
			r, err := decide(tc.text, tc.agent, tc.kind, tc.options...)
			if err != nil || r.GetOption() != tc.want || r.GetProblem() != "" {
				t.Errorf("%s: Decide = %v, %v; want %q", name, r, err, tc.want)
			}
		}
	}
	if r, err := decide(texts.OnlyBuildBot, "build-bot", kind, "stop", "wait"); err != nil || r.GetOption() != "" {
		t.Errorf("an option the blocker does not offer: Decide = %v, %v; want none", r, err)
	}
	if texts.Foreign != "" {
		if r, err := decide(texts.Foreign, "build-bot", kind, "retry", "stop"); err != nil || r.GetOption() != "" {
			t.Errorf("a policy that chooses what is not offered: Decide = %v, %v; want none", r, err)
		}
	}
	_, err := decide(texts.Broken, "build-bot", kind, "retry", "stop")
	refused(t, "a policy that Check refuses", err, codes.InvalidArgument)
	_, err = decide(texts.OnlyBuildBot, "build-bot", kind)
	refused(t, "a blocker with no options", err, codes.InvalidArgument)
}
