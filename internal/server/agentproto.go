package server

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/agentproto"
	"github.com/marcelomatao/dispatchyard/internal/agentsession"
	"github.com/marcelomatao/dispatchyard/internal/blocker"
	blockeranswer "github.com/marcelomatao/dispatchyard/internal/blocker/answer"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
)

// speakEvery is how often the leader asks the agent protocol plugins what
// their agents wait on, which is how long an answer may take to reach one.
const speakEvery = 5 * time.Second

// speak keeps the questions of Speakers' agents as blockers and hands them
// their answers, each plugin's apart so that none waits for another's, until
// ctx ends; wait waits for that.
func (a AgentSessions) speak(ctx context.Context, customers []eventlog.CustomerID, log *slog.Logger) (wait func()) {
	if a.Keys == nil || a.Signer == nil {
		return func() {}
	}
	var all sync.WaitGroup
	for _, s := range a.Speakers {
		b := agentproto.New(s, customers, agentproto.Services{Clock: a.Clock, Logger: log,
			Sessions: agentsession.New(a.Store, agentsession.Options{Clock: a.Clock, HeartbeatEvery: agentproto.HeartbeatEvery}),
			Blockers: blocker.NewService(a.Store, a.Keys, blocker.Options{Clock: a.Clock, Raised: a.raised(log)}),
			Answers:  blockeranswer.NewService(a.Store, a.Keys, a.Signer, blockeranswer.ServiceOptions{Clock: a.Clock})})
		all.Go(func() {
			t := time.NewTicker(speakEvery)
			defer t.Stop()
			said := ""
			for {
				err := b.Sync(ctx)
				if ctx.Err() != nil {
					return
				}
				now := "" // an agent that stays away is said once, not every tick
				if err != nil {
					now = err.Error()
				}
				if now != "" && now != said {
					log.WarnContext(ctx, "agents: hand questions and answers over", "plugin", s.Name, "err", err)
				}
				said = now
				select {
				case <-ctx.Done():
					return
				case <-t.C:
				}
			}
		})
	}
	return all.Wait
}
