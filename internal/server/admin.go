package server

import (
	"log/slog"

	"github.com/marcelomatao/dispatchyard/internal/agentsession"
	blockeranswer "github.com/marcelomatao/dispatchyard/internal/blocker/answer"
	"github.com/marcelomatao/dispatchyard/internal/blocker/delegation"
	"github.com/marcelomatao/dispatchyard/internal/customer"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/judgment"
	"github.com/marcelomatao/dispatchyard/internal/learned"
	"github.com/marcelomatao/dispatchyard/internal/lease"
	"github.com/marcelomatao/dispatchyard/internal/resource"
	grpctransport "github.com/marcelomatao/dispatchyard/internal/transport/grpc"
	httptransport "github.com/marcelomatao/dispatchyard/internal/transport/http"
)

// adminBackend returns the services the admin calls read and change, on
// the sessions' log: the customers, with configured those the settings
// name; the agents' sessions; the blockers and people's answers to them,
// with the sessions' keys and signer; and the delegations, with registered
// saying which agents are registered, nil meaning none. With no Store the
// calls answer Unavailable, and with no Keys the blockers' calls do.
func (a AgentSessions) adminBackend(configured []eventlog.CustomerID,
	registered func(eventlog.CustomerID, string) bool,
) (grpctransport.Backend, error) {
	if a.Store == nil {
		return grpctransport.Backend{}, nil
	}
	var keys customer.Keys
	if k, ok := a.Keys.(customer.Keys); ok {
		keys = k
	}
	customers, err := customer.NewService(a.Store, customer.Options{
		Clock: a.Clock, Configured: configured, Keys: keys,
	})
	if err != nil {
		return grpctransport.Backend{}, err
	}
	b := grpctransport.Backend{
		Customers: customers,
		Sessions:  agentsession.New(a.Store, agentsession.Options{Clock: a.Clock}),
		Delegations: delegation.NewService(a.Store, delegation.Options{
			Clock: a.Clock, Registered: registered,
		}),
		Learned:     learned.NewService(a.Store, a.Clock),
		LearnedUsed: a.Policy.UsesLearned,
		Clock:       a.Clock,
	}
	if a.Keys != nil {
		b.Rules = a.ruleService()
		b.Blockers = blockeranswer.NewService(a.Store, a.Keys, a.Signer, blockeranswer.ServiceOptions{Clock: a.Clock})
	}
	return b, nil
}

// boardOf returns what the board's pages read and change: the admin
// calls' services in b, so both see and record the same, and a's log, from
// which its timeline and the machines' room are read, with the rules and notes
// that a's keys open. log receives what goes wrong on a page.
func boardOf(b grpctransport.Backend, a AgentSessions, log *slog.Logger) httptransport.Board {
	store := a.Store
	board := httptransport.Board{
		Customers: b.Customers, Blockers: b.Blockers, Sessions: b.Sessions, Events: store,
		Rules: b.Rules, Learned: b.Learned, LearnedUsed: b.LearnedUsed,
		FreshSignIn: b.FreshSignIn, Clock: b.Clock, Logger: log,
	}
	if store != nil {
		board.Resources = resource.NewService(store, b.Clock)
		// The board reads the queue and answers for owners; it admits
		// nothing, so the lease policy does not matter here.
		board.Leases = lease.NewService(store, lease.Options{Clock: b.Clock})
	}
	if store != nil && a.Keys != nil {
		board.Notes = judgment.NewNotesService(store, a.Keys, b.Clock)
	}
	return board
}
