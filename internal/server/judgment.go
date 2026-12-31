package server

import (
	"context"
	"log/slog"
	"sync"
	"time"

	blockeranswer "github.com/marcelomatao/dispatchyard/internal/blocker/answer"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/judgment"
	"github.com/marcelomatao/dispatchyard/internal/rules"
)

// judgeEvery is how often the leader judges new blockers: long enough that
// those an agent raises together are in one digest.
const judgeEvery = 15 * time.Second

// Judgment is with what the judgment agent answers blockers.
type Judgment struct {
	// Small judges first, and Top, if any, what Small is not sure of.
	Small, Top judgment.Model
	// CallsAnHour bounds the model calls for each customer; zero means
	// judgment.DefaultCallsAnHour.
	CallsAnHour int
	// Agent runs the agent.
	Agent judgment.Runner
	// Ticks, when set, says when to judge, in place of a ticker, with a
	// tick for each customer. Tests drive it.
	Ticks <-chan time.Time
}

// judging reports whether a model answers blockers here: Judgment is set,
// with the model accounts it calls and what a rule's answers need too.
func (a AgentSessions) judging() bool {
	return a.Judgment != nil && a.ModelAccounts != nil && a.Store != nil && a.Keys != nil && a.Signer != nil
}

// judge answers the blockers of customers that no rule covers with the
// judgment agent, each customer's apart so that none waits for another's,
// until ctx ends; wait waits for that.
func (a AgentSessions) judge(ctx context.Context, customers []eventlog.CustomerID, log *slog.Logger) (wait func()) {
	if !a.judging() {
		return func() {}
	}
	j := judgment.NewJudge(a.Store, a.Keys, rules.NewService(a.Store, a.Keys, rules.Options{Clock: a.Clock}),
		blockeranswer.NewService(a.Store, a.Keys, a.Signer, blockeranswer.ServiceOptions{Clock: a.Clock}), a.ModelAccounts,
		judgment.Options{Small: a.Judgment.Small, Top: a.Judgment.Top, CallsAnHour: a.Judgment.CallsAnHour,
			Agent: a.Judgment.Agent, Left: a.Raised, Clock: a.Clock, Logger: log})
	var all sync.WaitGroup
	for _, c := range customers {
		all.Go(func() {
			ticks := a.Judgment.Ticks
			if ticks == nil {
				t := time.NewTicker(judgeEvery)
				defer t.Stop()
				ticks = t.C
			}
			for {
				select {
				case <-ctx.Done():
					return
				case <-ticks:
				}
				if _, err := j.Sweep(ctx, c); err != nil && ctx.Err() == nil {
					log.WarnContext(ctx, "judgment: judge the open blockers", "customer", string(c), "err", err)
				}
			}
		})
	}
	return all.Wait
}
