package server

import (
	"context"
	"log/slog"

	"github.com/marcelomatao/dispatchyard/internal/blocker"
	blockeranswer "github.com/marcelomatao/dispatchyard/internal/blocker/answer"
	"github.com/marcelomatao/dispatchyard/internal/judgment"
	"github.com/marcelomatao/dispatchyard/internal/rules"
)

// ruleService keeps the rules in these sessions' log.
func (a AgentSessions) ruleService() *rules.Service {
	return rules.NewService(a.Store, a.Keys, rules.Options{Clock: a.Clock, Policies: a.Policies})
}

// ruleAnswers answers blockers from their customer's rules, on these
// sessions' log. It is nil with no log, keys or signer: then nothing here
// can be sealed or signed, and every blocker waits for a person.
func (a AgentSessions) ruleAnswers() *rules.Answers {
	if a.Store == nil || a.Keys == nil || a.Signer == nil {
		return nil
	}
	return rules.NewAnswers(a.ruleService(),
		blockeranswer.NewService(a.Store, a.Keys, a.Signer, blockeranswer.ServiceOptions{Clock: a.Clock}))
}

// ruleProposer proposes rules from people's answers, or is nil as
// ruleAnswers is.
func (a AgentSessions) ruleProposer() *rules.Proposer {
	if a.Store == nil || a.Keys == nil || a.Signer == nil {
		return nil
	}
	return rules.NewProposer(a.ruleService(),
		blockeranswer.NewService(a.Store, a.Keys, a.Signer, blockeranswer.ServiceOptions{Clock: a.Clock}))
}

// raised returns what to call with each new blocker: it answers one that a
// rule covers, and tells Raised of any other, but for one that the judgment
// agent judges first: the leader tells Raised of it if people are to answer
// it. A rule that cannot be read leaves the blocker open, to be tried again
// by the leader's sweep.
func (a AgentSessions) raised(log *slog.Logger) func(context.Context, blocker.Blocker) {
	byRule := a.ruleAnswers()
	if byRule == nil {
		return a.Raised
	}
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return func(ctx context.Context, b blocker.Blocker) {
		answered, err := byRule.Answer(ctx, b)
		if err != nil {
			log.WarnContext(ctx, "rules: answer a new blocker", "blocker", b.ID, "customer", string(b.Customer), "err", err)
		}
		if !answered && a.Raised != nil && (!a.judging() || !judgment.Judges(b)) {
			a.Raised(ctx, b)
		}
	}
}
