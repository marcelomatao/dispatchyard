// Package delegation keeps what admins delegate to manager agents: the right
// to answer other agents' blockers, up to a highest level, for a stated
// scope, until an expiry. Delegations and their revocations are events in
// the customer's log; View rebuilds them, Service records them for admins,
// and MayAgentAnswer decides, from the delegations alone, whether a manager
// agent may answer a blocker. The package knows no transport: the admin API
// and the MCP answer tool call it.
//
// A delegation's scope is the list of the customer's registered agents
// whose blockers the manager agent may answer, named one by one. There is
// no wildcard, so a new agent is never covered by an old delegation, and a
// manager agent never answers its own blockers, even if its name is in the
// list. The scope never reaches another customer.
package delegation

import (
	"slices"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/blocker"
	"github.com/marcelomatao/dispatchyard/internal/blocker/answer"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
)

// Agent is a registered agent: its customer and its name in the registry.
type Agent struct {
	Customer eventlog.CustomerID
	Name     string
}

// Scope is what a delegation covers.
type Scope struct {
	// Agents are the names of the registered agents, of the delegation's
	// customer, whose blockers the manager agent may answer.
	Agents []string
}

// Delegation lets the manager agent Agent of Customer answer the blockers
// of the agents in Scope, up to MaxLevel, from GrantedAt until ExpiresAt or
// until it is revoked. By is the admin who delegated it.
type Delegation struct {
	ID        string
	Customer  eventlog.CustomerID
	Agent     string
	MaxLevel  blocker.Level
	Scope     Scope
	By        string
	GrantedAt time.Time
	ExpiresAt time.Time
	// RevokedAt is when it was revoked, and RevokedBy by which admin; zero
	// while it is not.
	RevokedAt time.Time
	RevokedBy string
}

// MayAgentAnswer reports whether the manager agent may answer the blocker
// b at now under one of the delegations, and returns that delegation. It
// decides from its arguments alone: a delegation counts only when it is
// agent's, of agent's and b's customer, granted, not expired and never
// revoked, covers b's agent, which is not agent itself, and reaches b's
// level. Both b's level and the delegation's own must be levels a manager
// agent may answer at all (answer.KindMayAnswer, the fixed limits of phase
// 1), so a delegation that claims more than them, as a log written by
// another build could, counts for nothing.
func MayAgentAnswer(delegations []Delegation, agent Agent, b blocker.Blocker, now time.Time) (Delegation, bool) {
	if agent.Customer == "" || agent.Name == "" || b.Customer != agent.Customer ||
		b.Agent == "" || b.Agent == agent.Name || !agentMayAnswer(b.Level) {
		return Delegation{}, false
	}
	for _, d := range delegations {
		if d.Customer == agent.Customer && d.Agent == agent.Name && d.inForce(now) &&
			agentMayAnswer(d.MaxLevel) && b.Level <= d.MaxLevel && d.covers(b.Agent) {
			return d.clone(), true
		}
	}
	return Delegation{}, false
}

// Answerer returns d's manager agent as the answerer of an answer it gives
// under d, for answer.Signer: its highest level is d's, never one the agent
// claims, and issuer and subject are its agent token's issuer and client id.
// The signer still checks the level against the blocker and the fixed
// limits, so a delegation that claims more than them signs nothing.
func (d Delegation) Answerer(issuer, subject string) answer.Answerer {
	return answer.Answerer{Kind: answer.ManagerAgent, Name: d.Agent, Issuer: issuer, Subject: subject,
		MaxLevel: d.MaxLevel}
}

// agentMayAnswer reports whether a manager agent may answer level l at
// all. The limits are answer.KindMayAnswer's; this package keeps none of
// its own.
func agentMayAnswer(l blocker.Level) bool { return answer.KindMayAnswer(answer.ManagerAgent, l) }

// inForce reports whether d holds at now.
func (d Delegation) inForce(now time.Time) bool {
	return d.RevokedAt.IsZero() && !now.Before(d.GrantedAt) && now.Before(d.ExpiresAt)
}

// covers reports whether d's scope names agent.
func (d Delegation) covers(agent string) bool {
	return agent != "" && slices.Contains(d.Scope.Agents, agent)
}

// clone returns d with its own copy of the scope.
func (d Delegation) clone() Delegation {
	d.Scope.Agents = slices.Clone(d.Scope.Agents)
	return d
}
