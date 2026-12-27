package rules

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	policyv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/plugin/policy/v1"
	"github.com/marcelomatao/dispatchyard/internal/blocker"
	"github.com/marcelomatao/dispatchyard/internal/mask"
)

// MaxPolicyLen is the longest policy a rule may hold, in characters.
const MaxPolicyLen = 20_000

// policyWait is how long one call to a policy plugin may take. An agent that
// raises a blocker waits for one such call.
const policyWait = 2 * time.Second

// Policy chooses a rule's answer, in place of one option that is always the
// same: a text in Language, such as "cedar", that the policy plugin for it
// decides by.
type Policy struct {
	Language string `json:"language"`
	Text     string `json:"text"`
}

// Check says what is wrong with p that no plugin is needed to see, or "".
func (p Policy) Check() string {
	switch {
	case !blocker.ValidKind(p.Language):
		return "names no language"
	case strings.TrimSpace(p.Text) == "":
		return "has no text"
	case !utf8.ValidString(p.Text) || utf8.RuneCountInString(p.Text) > MaxPolicyLen:
		return fmt.Sprintf("is not UTF-8 or over %d characters", MaxPolicyLen)
	case mask.Mask(p.Text) != p.Text:
		return "holds what looks like a secret"
	}
	return ""
}

// Policies decide by the policies of rules, through the plugin of each
// language. The zero value has none.
type Policies map[string]policyv1.PolicyClient

// errPolicy is why a policy chose nothing for a blocker, though its plugin
// answered. No error of a decision holds the plugin's own words, which may
// quote the blocker: errors are logged, and what a blocker says is sealed.
var errPolicy = errors.New("rules: the policy failed on this blocker")

// check returns ErrInvalid, with what the plugin says, for a policy that
// cannot decide, or whose language this broker has no plugin for.
func (ps Policies) check(ctx context.Context, p Policy) error {
	c, ok := ps[p.Language]
	if !ok {
		return invalidf("this broker has no policy plugin for %q", p.Language)
	}
	ctx, cancel := context.WithTimeout(ctx, policyWait)
	defer cancel()
	r, err := c.Check(ctx, &policyv1.CheckRequest{Policy: p.Text})
	if err != nil {
		return fmt.Errorf("rules: the %s policy plugin did not check a policy: %s", p.Language, status.Code(err))
	}
	if problem := r.GetProblem(); problem != "" {
		return invalidf("the %s policy: %s", p.Language, clip(problem))
	}
	return nil
}

// decide returns the option p chooses for b, or "" for none: errPolicy when
// it failed on b or its plugin refused it, and any other error when the
// plugin did not answer. What the plugin returns is held to b's options.
func (ps Policies) decide(ctx context.Context, p Policy, b blocker.Blocker) (string, error) {
	c, ok := ps[p.Language]
	if !ok {
		return "", fmt.Errorf("%w: this broker has no policy plugin for %q", errPolicy, p.Language)
	}
	in := &policyv1.Blocker{Agent: b.Agent, Kind: b.Kind, Repo: b.Repo, Question: b.Question, HoldsUp: b.HoldsUp,
		Options: b.Options, RaisedAt: timestamppb.New(b.RaisedAt)}
	for _, e := range b.Evidence {
		in.Evidence = append(in.Evidence, &policyv1.Evidence{Text: e.Text, Source: e.Source, SeenAt: timestamppb.New(e.SeenAt)})
	}
	ctx, cancel := context.WithTimeout(ctx, policyWait)
	defer cancel()
	r, err := c.Decide(ctx, &policyv1.DecideRequest{Policy: p.Text, Blocker: in})
	switch code := status.Code(err); {
	case code == codes.InvalidArgument:
		return "", fmt.Errorf("%w: the %s policy plugin says %s", errPolicy, p.Language, code)
	case err != nil:
		return "", fmt.Errorf("rules: the %s policy plugin did not decide: %s", p.Language, code)
	case r.GetProblem() != "":
		return "", fmt.Errorf("%w: the %s policy plugin found a problem", errPolicy, p.Language)
	case r.GetOption() != "" && !slices.Contains(b.Options, r.GetOption()):
		return "", fmt.Errorf("%w: the plugin chose an option that the blocker does not offer", errPolicy)
	}
	return r.GetOption(), nil
}

// clip keeps a plugin's message to a length a page can show.
func clip(s string) string {
	const most = 1000
	if r := []rune(s); len(r) > most {
		return string(r[:most]) + "…"
	}
	return s
}
