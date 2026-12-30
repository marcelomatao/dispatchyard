// Package policy serves the policy plugins' protocol for any language, so
// that the plugin of one is only what the language itself needs.
package policy

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	policyv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/plugin/policy/v1"
	"github.com/marcelomatao/dispatchyard/sdk/go/plugin"
)

const (
	// MaxLen is the longest policy, in characters. A test keeps it equal to
	// the broker's own limit.
	MaxLen = 20_000
	// wait is how long one call may take, under the two seconds the broker
	// gives it, so that a slow policy is told from a plugin that is away.
	wait = 1500 * time.Millisecond
)

// Language reads policies in one policy language.
type Language interface {
	// Parse returns the policy that text holds. Its error is for the person
	// who wrote the text.
	Parse(ctx context.Context, text string) (Decider, error)
}

// Decider is one policy.
type Decider interface {
	// Decide returns every option the policy chooses for b. An error is that
	// the policy failed on b. It ends soon after ctx does.
	Decide(ctx context.Context, b *policyv1.Blocker) ([]string, error)
}

// Plugin is the program of a policy plugin that needs no grants, with its
// manifest.
func Plugin(manifest []byte, l Language) plugin.Plugin {
	return plugin.Plugin{Manifest: manifest,
		Configure: func(context.Context, plugin.Grants) error { return nil },
		Register:  func(r grpc.ServiceRegistrar) { policyv1.RegisterPolicyServer(r, &server{language: l}) }}
}

type server struct {
	policyv1.UnimplementedPolicyServer
	language Language
}

func (s *server) parse(ctx context.Context, text string) (Decider, error) {
	switch {
	case strings.TrimSpace(text) == "":
		return nil, fmt.Errorf("the policy is empty")
	case utf8.RuneCountInString(text) > MaxLen:
		return nil, fmt.Errorf("the policy is over %d characters", MaxLen)
	}
	return s.language.Parse(ctx, text)
}

// Check implements the protocol.
func (s *server) Check(ctx context.Context, r *policyv1.CheckRequest) (*policyv1.CheckResponse, error) {
	ctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	if _, err := s.parse(ctx, r.GetPolicy()); err != nil {
		return &policyv1.CheckResponse{Problem: clip(err)}, nil
	}
	return &policyv1.CheckResponse{}, nil
}

// Decide implements the protocol.
func (s *server) Decide(ctx context.Context, r *policyv1.DecideRequest) (*policyv1.DecideResponse, error) {
	ctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	p, err := s.parse(ctx, r.GetPolicy())
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, clip(err))
	}
	b := r.GetBlocker()
	if len(b.GetOptions()) == 0 {
		return nil, status.Error(codes.InvalidArgument, "the blocker has no options")
	}
	chosen, err := p.Decide(ctx, b)
	switch {
	case err != nil:
		return &policyv1.DecideResponse{Problem: clip(err)}, nil
	case len(chosen) != 1:
		return &policyv1.DecideResponse{}, nil
	case !slices.Contains(b.GetOptions(), chosen[0]):
		return &policyv1.DecideResponse{Problem: fmt.Sprintf("the policy chose %q, which the blocker does not offer", chosen[0])}, nil
	}
	return &policyv1.DecideResponse{Option: chosen[0]}, nil
}

// clip is what err says, or the start of it when it is long.
func clip(err error) string {
	const most = 2000
	if r := []rune(err.Error()); len(r) > most {
		return string(r[:most]) + "…"
	}
	return err.Error()
}
