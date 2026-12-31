// Package replaytest records logs of made-up work, for the tests of
// replays.
package replaytest

import (
	"fmt"
	"math/rand/v2"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/agentsession"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/lease"
	"github.com/marcelomatao/dispatchyard/internal/resource"
)

const (
	mib = 1 << 20
	gib = 1 << 30
	// Class is the task class of the recorded model calls.
	Class = "code-review"
)

// Policy is the lease policy that Record's calls went by: the evaluation of
// the models has it wrong, and calls explore.
func Policy() lease.Policy {
	p := lease.DefaultPolicy()
	p.Models = map[string]lease.ModelChoice{Class: {Learn: true, Explore: lease.MaxExplore, Models: []lease.ModelOption{
		{Account: "claude", Model: "large", Evaluated: lease.Record{Succeeded: 18, Failed: 2}, Cost: 3},
		{Account: "openai", Model: "small", Evaluated: lease.Record{Succeeded: 8, Failed: 2}, Cost: 1},
	}}}
	return p
}

// Record writes to store customer c's log of rounds rounds, 10 minutes
// apart. In each, one of two bots runs a test that needs about 1 GiB, on one of two machines
// of which one takes twice as long, and one of six reviewers asks a review of
// a model, of which the cheap one does better than the evaluation says. Every fortieth
// change is large, and only its test fails. A call that can wait is asked for every
// sixth round. Tokens reset every 5 hours, about half used.
func Record(t *testing.T, store eventlog.Store, c eventlog.CustomerID, rounds int) {
	t.Helper()
	ctx, rng := t.Context(), rand.New(rand.NewPCG(7, 7)) //nolint:gosec // made-up work
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	leases := lease.NewService(store, lease.Options{Clock: clock, Policy: Policy()})
	room := resource.NewService(store, clock)
	sessions := agentsession.New(store, agentsession.Options{Clock: clock})
	holder := func(name string) lease.Holder {
		s, err := sessions.Register(ctx, agentsession.Agent{Customer: c, Name: name}, "")
		must(err)
		return lease.Holder{Customer: c, SessionID: s.ID, Agent: name, Owner: "ana"}
	}
	bots := []lease.Holder{holder("bot"), holder("bot-2")}
	var reviewers []lease.Holder
	for i := range 6 {
		reviewers = append(reviewers, holder(fmt.Sprintf("reviewer-%d", i)))
	}
	resets, used := now.Add(5*time.Hour), 0.0
	for i := range rounds {
		now = now.Add(9 * time.Minute)
		h := bots[i%len(bots)]
		if !now.Before(resets) {
			resets, used = resets.Add(5*time.Hour), 0
		}
		used += 1500 + 500*rng.Float64()
		for _, a := range []string{"claude", "openai"} {
			must(room.ReportAccount(ctx, c, "plugin:accounts", resource.Account{Name: a, Provider: "test",
				Quotas: []resource.Quota{{Name: "tokens", Limit: 100000, Used: uint64(used), ResetsAt: resets}}}))
		}
		roomiest := []string{"fast", "slow"}[rng.IntN(2)]
		for _, m := range []string{"fast", "slow"} {
			free := uint64(100)
			if m == roomiest {
				free = 120
			}
			must(room.ReportMachine(ctx, c, "node:"+m, resource.Machine{Name: m, Memory: resource.Amount{Total: 200 * gib, Free: free * gib},
				Disk: resource.Amount{Total: 900 * gib, Free: 800 * gib}}))
		}
		if i%6 == 0 {
			l, err := leases.Request(ctx, h, lease.Step{Kind: "model_call", Repo: "shop", Command: "summary", CanWait: true}, lease.Amounts{})
			must(err)
			_, err = leases.Release(ctx, h, l.ID, lease.Amounts{}, lease.Change{})
			must(err)
		}

		reviewer := reviewers[i%len(reviewers)]
		l, err := leases.Request(ctx, reviewer, lease.Step{Kind: "model_call", Repo: "shop", Command: "review", TaskClass: Class, Level: "A"}, lease.Amounts{})
		must(err)
		_, err = leases.Start(ctx, c, "agent:"+reviewer.Agent, l.ID)
		must(err)
		outcome := lease.Succeeded
		if rng.Float64() < map[string]float64{"large": 0.1, "small": 0.05}[l.Model] {
			outcome = lease.Failed
		}
		_, err = leases.Outcome(ctx, reviewer, l.ID, outcome)
		must(err)
		_, err = leases.Release(ctx, reviewer, l.ID, lease.Amounts{}, lease.Change{})
		must(err)

		l, err = leases.Request(ctx, h, lease.Step{Kind: "test", Repo: "shop", Command: fmt.Sprintf("make check-%d", i%3)}, lease.Amounts{})
		must(err)
		_, _, err = leases.StartOn(ctx, c, l.Machine, l.ID, "")
		must(err)
		took := 20 + 5*rng.Float64()
		if l.Machine == "slow" {
			took *= 2
		}
		now = now.Add(time.Duration(took * float64(time.Second)))
		lines, none := 50+rng.Uint64N(100), uint64(0)
		outcome = lease.Succeeded
		if i%40 == 39 {
			lines, outcome = 5000, lease.Failed
		}
		must(leases.MeasuredUse(ctx, c, l.Machine, l.ID, (900+rng.Uint64N(200))*mib))
		must(leases.OutcomeOn(ctx, c, "ssh", l.Machine, l.ID, outcome))
		_, err = leases.Release(ctx, h, l.ID, lease.Amounts{DiskBytes: gib}, lease.Change{LinesAdded: &lines, LinesRemoved: &none})
		must(err)
	}
}
