package server

import (
	"context"
	"log/slog"
	"time"

	modelaccountv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/plugin/modelaccount/v1"
	"github.com/marcelomatao/dispatchyard/internal/agentproto"
	"github.com/marcelomatao/dispatchyard/internal/agentsession"
	"github.com/marcelomatao/dispatchyard/internal/blocker"
	blockeranswer "github.com/marcelomatao/dispatchyard/internal/blocker/answer"
	"github.com/marcelomatao/dispatchyard/internal/erase"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/learning"
	"github.com/marcelomatao/dispatchyard/internal/lease"
	"github.com/marcelomatao/dispatchyard/internal/modelaccount"
	"github.com/marcelomatao/dispatchyard/internal/modelkey"
	"github.com/marcelomatao/dispatchyard/internal/resource"
	"github.com/marcelomatao/dispatchyard/internal/rules"
	"github.com/marcelomatao/dispatchyard/internal/steprun"
	mcptransport "github.com/marcelomatao/dispatchyard/internal/transport/mcp"
)

// sweepEvery is how often a server looks for agent sessions whose
// heartbeats stopped. It is well under a heartbeat interval, so a session
// is marked soon after its deadline.
const sweepEvery = 5 * time.Second

// learningStops is how long a stopping broker waits for the learning loops.
const learningStops = 2 * time.Second

// AgentSessions configures agents' sessions: the log the MCP tools record
// them in, and the sweeper that marks them stale.
type AgentSessions struct {
	// Store is the event log the MCP tools record to and read from. Nil
	// serves them without one: register, heartbeat and raise_blocker
	// answer that they are not available, and nothing is swept. The caller
	// opens and closes it.
	Store eventlog.Store
	// Clock gives the time of every event. Nil means time.Now.
	Clock func() time.Time
	// Ticks, when set, says when to look for stale sessions, in place of a
	// ticker every few seconds. Tests drive the sweeper with it.
	Ticks <-chan time.Time
	// Keys seal the blockers agents raise in these sessions. Nil serves
	// raise_blocker as not available.
	Keys blocker.Keys
	// Signer signs the answers to their blockers with the broker's key.
	// Nil records none.
	Signer *blockeranswer.Signer
	// Policy is what admission decides leases by. One with no floors
	// means lease.DefaultPolicy.
	Policy lease.Policy
	// Raised, when set, is called with each new blocker that people are to
	// answer, as blocker.Options.Raised says, or by the leader once the
	// judgment agent leaves it to them: the notifier, for one.
	Raised func(context.Context, blocker.Blocker)
	// Vault issues the keys of model calls' leases, which steps trade at
	// VaultAddress. Nil starts model calls with no key.
	Vault        modelkey.Vault
	VaultAddress string
	// Runners are the runner plugins that run the steps of leases on
	// their machines, by machine, for steps sent to the broker. None
	// serves no such path.
	Runners map[steprun.Machine]steprun.Runner
	// ModelAccounts is the plugin that calls models for the broker. Nil
	// calls none.
	ModelAccounts modelaccountv1.ModelAccountClient
	// Policies decide for the rules that hold a policy, by language.
	Policies rules.Policies
	// Judgment is with what the judgment agent answers, through
	// ModelAccounts, the blockers that no rule covers and a model may. Nil
	// leaves them all to people.
	Judgment *Judgment
	// Speakers are the plugins that speak for agents that do not speak MCP.
	Speakers []agentproto.Speaker
}

// modelKeys is the service that starts model calls and revokes their keys,
// on store.
func (a AgentSessions) modelKeys(store eventlog.Store) *modelkey.Service {
	return modelkey.New(store, modelkey.Options{Vault: a.Vault, Address: a.VaultAddress,
		Lease: lease.Options{Clock: a.Clock, Policy: a.Policy}})
}

// starter starts model calls' leases for the transports, or nil with no
// log.
func (a AgentSessions) starter() mcptransport.Starter {
	if a.Store == nil {
		return nil
	}
	return a.modelKeys(a.Store)
}

// stepper runs leased steps through Runners for the transports, or nil
// with none or no log.
func (a AgentSessions) stepper(log *slog.Logger) mcptransport.Stepper {
	if a.Store == nil || len(a.Runners) == 0 {
		return nil
	}
	return steprun.New(a.Store, steprun.Options{Runners: a.Runners, Logger: log,
		Lease: lease.Options{Clock: a.Clock, Policy: a.Policy}})
}

// mcpOptions are the MCP server's options for these sessions.
func (a AgentSessions) mcpOptions(version string, log *slog.Logger) mcptransport.ServerOptions {
	return mcptransport.ServerOptions{Version: version, Logger: log, Log: a.Store, Clock: a.Clock, Keys: a.Keys,
		Signer: a.Signer, LeasePolicy: a.Policy, Raised: a.raised(log)}
}

// answerKeys are the public keys to publish for agents to check answers
// with: the Signer's, or none without one.
func (a AgentSessions) answerKeys() []blockeranswer.PublicKey {
	if a.Signer == nil {
		return nil
	}
	return []blockeranswer.PublicKey{a.Signer.PublicKey()}
}

// reportQuotas records what the model-account plugin says of its accounts'
// quotas, beside the sweeps so that a slow provider holds none up, until
// ctx ends; wait waits for it to end.
func (a AgentSessions) reportQuotas(ctx context.Context, customers []eventlog.CustomerID, log *slog.Logger) (wait func()) {
	if a.ModelAccounts == nil {
		return func() {}
	}
	r := modelaccount.NewReporter(a.ModelAccounts, resource.NewService(a.Store, a.Clock), log)
	t := time.NewTicker(modelaccount.Every)
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer t.Stop()
		r.Run(ctx, customers, t.C)
	}()
	return func() { <-done }
}

// startSweeper marks stale the sessions of customers whose heartbeats
// stopped, asks the owners of those sessions' leases what happened,
// releases the leases whose grant lapsed before the step started, grants
// the queued steps that have room now, in queue order, takes back a lease
// on each machine that got tight, revokes the keys of released model calls,
// answers the open blockers that a rule covers, proposes rules from people's
// answers, has the judgment agent judge the other blockers, speaks with the
// agents of the agent protocol plugins, and runs the learning loops, until ctx ends or stop is called; stop waits for it to end.
// With no Store it does nothing.
func (a AgentSessions) startSweeper(ctx context.Context, customers []eventlog.CustomerID,
	log *slog.Logger) (stop func()) {
	if a.Store == nil || len(customers) == 0 {
		return func() {}
	}
	sweeper := agentsession.NewSweeper(a.Store, agentsession.SweeperOptions{
		Clock: a.Clock, Customers: customers, Logger: log,
	})
	ticks, stopTicker := a.Ticks, func() {}
	if ticks == nil {
		t := time.NewTicker(sweepEvery)
		ticks, stopTicker = t.C, t.Stop
	}
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	leases := lease.NewService(a.Store, lease.Options{Clock: a.Clock, Policy: a.Policy})
	keys, byRule, proposer, erased := a.modelKeys(a.Store), a.ruleAnswers(), a.ruleProposer(), a.eraser()
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	quotas, judged := a.reportQuotas(ctx, customers, log), a.judge(ctx, customers, log)
	spoken := a.speak(ctx, customers, log)
	stopLearning := learning.Start(ctx, learning.All(a.Store, a.Clock, a.Policy),
		learning.Options{Customers: customers, Logger: log})
	go func() {
		defer close(done)
		defer quotas()
		defer judged()
		defer spoken()
		defer stopLearning(learningStops)
		// It ends only when ctx does; each failed sweep is logged.
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticks:
			}
			if _, err := sweeper.Sweep(ctx); err != nil && ctx.Err() == nil {
				log.WarnContext(ctx, "agent sessions: sweep for stale sessions", "err", err)
			}
			for _, c := range customers {
				if _, err := leases.Lapse(ctx, c); err != nil && ctx.Err() == nil {
					log.WarnContext(ctx, "leases: release the grants that lapsed", "customer", string(c), "err", err)
				}
				if _, err := leases.Admit(ctx, c); err != nil && ctx.Err() == nil {
					log.WarnContext(ctx, "leases: grant the queued steps that have room", "customer", string(c), "err", err)
				}
				if _, err := leases.AskOwners(ctx, c); err != nil && ctx.Err() == nil {
					log.WarnContext(ctx, "leases: ask the owners of silent agents' leases", "customer", string(c), "err", err)
				}
				if _, err := leases.TakeBack(ctx, c); err != nil && ctx.Err() == nil {
					log.WarnContext(ctx, "leases: take back from tight machines", "customer", string(c), "err", err)
				}
				if _, err := keys.RevokeReleased(ctx, c); err != nil && ctx.Err() == nil {
					log.WarnContext(ctx, "leases: revoke the keys of released model calls", "customer", string(c), "err", err)
				}
				if erased != nil {
					if err := erased.Finish(ctx, c); err != nil && ctx.Err() == nil {
						log.WarnContext(ctx, "erase: finish the removals in the log", "customer", string(c), "err", err)
					}
				}
				if byRule == nil {
					continue
				}
				if _, err := byRule.Sweep(ctx, c); err != nil && ctx.Err() == nil {
					log.WarnContext(ctx, "rules: answer the open blockers they cover", "customer", string(c), "err", err)
				}
				if _, err := proposer.Sweep(ctx, c); err != nil && ctx.Err() == nil {
					log.WarnContext(ctx, "rules: propose from people's answers", "customer", string(c), "err", err)
				}
			}
		}
	}()
	return func() {
		cancel()
		<-done
		stopTicker()
	}
}

// eraser finishes the removals of texts that the logs record, nil without
// keys that can be destroyed.
func (a AgentSessions) eraser() *erase.Service {
	keys, ok := a.Keys.(erase.Keys)
	if !ok {
		return nil
	}
	return erase.NewService(a.Store, keys, a.Clock)
}
