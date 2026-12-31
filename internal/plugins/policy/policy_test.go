package policy

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	policyv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/plugin/policy/v1"
	"github.com/marcelomatao/dispatchyard/internal/rules"
)

// policyWait is how long the broker waits for a call.
const policyWait = 2 * time.Second

// words is a language whose policy is the options it chooses, one a word.
type words struct{}

type list []string

func (words) Parse(_ context.Context, text string) (Decider, error) {
	switch text {
	case "broken":
		return nil, errors.New("no such word")
	case "hang": // and does not look at its context
		for { //nolint:revive,staticcheck // what a parser that never ends does
		}
	case "fill":
		var all [][]byte
		for len(all) < 1<<30 {
			all = append(all, bytes.Repeat([]byte("x"), 1<<20))
		}
	}
	return list(strings.Fields(text)), nil
}

func (l list) Decide(ctx context.Context, _ *policyv1.Blocker) ([]string, error) {
	if l[0] == "slow" {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return l, nil
}

func TestDecide(t *testing.T) {
	s := &server{language: words{}}
	for name, tc := range map[string]struct {
		text, option string
		problem      bool
	}{
		"one option":          {text: "retry", option: "retry"},
		"two options":         {text: "retry stop"},
		"one not offered":     {text: "launch", problem: true},
		"a policy that hangs": {text: "slow", problem: true},
	} {
		r, err := s.Decide(t.Context(), &policyv1.DecideRequest{Policy: tc.text, Blocker: &policyv1.Blocker{Options: []string{"retry", "stop"}}})
		if err != nil || r.GetOption() != tc.option || (r.GetProblem() != "") != tc.problem {
			t.Errorf("%s: Decide = %v, %v", name, r, err)
		}
	}
	for name, r := range map[string]*policyv1.DecideRequest{
		"no options":      {Policy: "retry", Blocker: &policyv1.Blocker{}},
		"no blocker":      {Policy: "retry"},
		"a broken policy": {Policy: "broken", Blocker: &policyv1.Blocker{Options: []string{"retry"}}},
	} {
		if _, err := s.Decide(t.Context(), r); status.Code(err) != codes.InvalidArgument {
			t.Errorf("%s: Decide = %v, want InvalidArgument", name, err)
		}
	}
}

func TestCheck(t *testing.T) {
	s := &server{language: words{}}
	for text, ok := range map[string]bool{
		"retry": true, "broken": false, "": false, " \n": false,
		strings.Repeat("é", MaxLen): true, strings.Repeat("é", MaxLen+1): false,
	} {
		r, err := s.Check(t.Context(), &policyv1.CheckRequest{Policy: text})
		if err != nil || (r.GetProblem() == "") != ok {
			t.Errorf("Check of %.10q = %v, %v", text, r, err)
		}
	}
}

func TestTheLimitIsTheBrokers(t *testing.T) {
	if MaxLen != rules.MaxPolicyLen {
		t.Errorf("MaxLen is %d and the broker's is %d", MaxLen, rules.MaxPolicyLen)
	}
}
