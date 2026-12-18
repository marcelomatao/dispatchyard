// Package agentsession keeps agents' sessions with the broker: an agent
// registers to start one, keeps it alive with heartbeats, and the broker
// marks it stale when the heartbeats stop. Each of these is an event in the
// customer's log, and View rebuilds the sessions from them, so the board
// shows which agents run, in which sessions, and which went quiet.
//
// Service registers and heartbeats; Sweeper marks sessions stale. Both
// decide from the log's head and append after it (views.Runner.Append), so
// two brokers on one log never mark a session stale that a heartbeat has
// just kept alive. The package knows no transport.
package agentsession

import (
	"crypto/rand"
	"encoding/json"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
)

// The event types, with the JSON data each carries (schema version 1).
// Times are RFC 3339 in UTC.
const (
	// TypeRegistered starts a session: {"session_id", "agent", "owner",
	// "label" (may be empty), "heartbeat_seconds", "stale_at"}.
	TypeRegistered = "dev.dispatchyard.agent.session.registered"
	// TypeHeartbeat keeps a session alive, and brings a stale one back:
	// {"session_id", "doing" (may be empty), "stale_at"}.
	TypeHeartbeat = "dev.dispatchyard.agent.session.heartbeat"
	// TypeStale marks a session whose heartbeats stopped: {"session_id",
	// "stale_at"}, the deadline that passed. The broker is its actor.
	TypeStale = "dev.dispatchyard.agent.session.stale"
)

// schemaVersion is the version of the events' data.
const schemaVersion = 1

const (
	source = "/agent-sessions"
	// brokerActor is the actor of the events the broker makes by itself.
	brokerActor = "broker"
)

// Agent is the agent a session belongs to, as its caller was checked.
type Agent struct {
	Customer eventlog.CustomerID
	// Name is the registered agent's name, and Owner the person it belongs to.
	Name, Owner string
}

// actor is the agent as an event's actor.
func (a Agent) actor() string { return "agent:" + a.Name }

type registeredData struct {
	SessionID        string    `json:"session_id"`
	Agent            string    `json:"agent"`
	Owner            string    `json:"owner"`
	Label            string    `json:"label"`
	HeartbeatSeconds int64     `json:"heartbeat_seconds"`
	StaleAt          time.Time `json:"stale_at"`
}

type heartbeatData struct {
	SessionID string    `json:"session_id"`
	Doing     string    `json:"doing"`
	StaleAt   time.Time `json:"stale_at"`
}

type staleData struct {
	SessionID string    `json:"session_id"`
	StaleAt   time.Time `json:"stale_at"`
}

func registered(a Agent, id, label string, every time.Duration, at, staleAt time.Time) eventlog.Event {
	return newEvent(a.Customer, a.actor(), TypeRegistered, id, at, registeredData{
		SessionID: id, Agent: a.Name, Owner: a.Owner, Label: label,
		HeartbeatSeconds: int64(every / time.Second), StaleAt: staleAt.UTC(),
	})
}

func heartbeat(a Agent, id, doing string, at, staleAt time.Time) eventlog.Event {
	return newEvent(a.Customer, a.actor(), TypeHeartbeat, id, at,
		heartbeatData{SessionID: id, Doing: doing, StaleAt: staleAt.UTC()})
}

func stale(c eventlog.CustomerID, id string, staleAt, at time.Time) eventlog.Event {
	return newEvent(c, brokerActor, TypeStale, id, at, staleData{SessionID: id, StaleAt: staleAt.UTC()})
}

func newEvent(c eventlog.CustomerID, actor, typ, subject string, at time.Time, data any) eventlog.Event {
	b, err := json.Marshal(data)
	if err != nil {
		// The data types above are plain structs that always marshal.
		panic("agentsession: marshal event data: " + err.Error())
	}
	return eventlog.Event{
		ID: rand.Text(), Source: source, Type: typ, Subject: subject, Time: at.UTC(),
		DataContentType: "application/json", Data: b,
		Customer: c, Actor: actor, SchemaVersion: schemaVersion,
	}
}
