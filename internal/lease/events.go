package lease

import (
	"crypto/rand"
	"encoding/json"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
)

// The event types, one per move, with the JSON data each carries (schema
// version 1). Times are RFC 3339 in UTC.
const (
	// TypeRequested opens a lease: {"lease_id", "session_id", "agent",
	// "owner", "step": {"kind", "repo", "command"}, "estimate":
	// {"memory_bytes", "disk_bytes", "cpu_millis", "tokens"}}. The step's
	// text is masked.
	TypeRequested = "dev.dispatchyard.lease.requested"
	// TypeQueued: {"lease_id", "reason"}, why there is no room yet.
	TypeQueued = "dev.dispatchyard.lease.queued"
	// TypeGranted: {"lease_id", "machine", "account", "lapses_at", "room":
	// {"memory_bytes", "disk_bytes"}}, the machine or model account held
	// (one of them is empty), when the grant lapses unless the step starts,
	// and, on a machine, the room held for the step, its memory being the
	// step's cap. For a model call whose model the broker chose, "model" is
	// it, and "explored" is true when it is another than the best, to learn
	// how it does.
	// "queue" is true when the machine is a queue of another scheduler's.
	TypeGranted = "dev.dispatchyard.lease.granted"
	// TypeStarted: {"lease_id"}, the step started under the grant.
	TypeStarted = "dev.dispatchyard.lease.started"
	// TypeReleased: {"lease_id", "reason", "used": {"memory_bytes",
	// "disk_bytes", "cpu_millis", "tokens"}}, with reason "released" by
	// the agent or "lapsed" by the broker, and what the step used, if
	// known.
	TypeReleased = "dev.dispatchyard.lease.released"
	// TypeTakenBack: {"lease_id", "reason"}, why the owner is asked to hold
	// or stop the step.
	TypeTakenBack = "dev.dispatchyard.lease.taken_back"
	// TypeOwnerAsked: {"lease_id", "reason"}, what the owner is asked
	// about: the lease's session stopped its heartbeats. The lease stays
	// where it was; only the owner releases or keeps it.
	TypeOwnerAsked = "dev.dispatchyard.lease.owner_asked"
	// TypeKept: {"lease_id"}, the owner's answer that the step goes on and
	// the lease is still held.
	TypeKept = "dev.dispatchyard.lease.kept"
	// TypeChangeClaimed: {"lease_id", "change": {"commits",
	// "lines_added", "lines_removed", "files"}}, the size of the change
	// the step made, as its agent says at release. A count left out is
	// unknown. "over_usual" is the lines that 95% of its class's changes
	// stay within, when this one is far above what is usual.
	TypeChangeClaimed = "dev.dispatchyard.lease.change_claimed"
	// TypeMeasured: {"lease_id", "machine", "peak_memory_bytes",
	// "without_caches"}, the most memory the step used, as the node agent of
	// the machine the lease holds, or the runner that ran it there, measured
	// it, once the step ended. With "without_caches" it is the most that was
	// seen while the step ran, less the file caches the kernel can take
	// back; without it, it may count those too, which fill whatever room a
	// step has.
	TypeMeasured = "dev.dispatchyard.lease.measured"
	// TypeOutcome: {"lease_id", "outcome"}, whether the step did what it was
	// for, "succeeded" or "failed": by the runner that ran it, from its
	// exit code, or as its agent claims. A lease takes one of each, the
	// agent's only before the runner's, which then takes its place.
	TypeOutcome = "dev.dispatchyard.lease.outcome"
	// TypePlaced: {"lease_id", "machine", "pod_uid"}, the Kubernetes pod a
	// running lease's step runs in on its machine, by the uid the cluster
	// gave it, as the runner that made it says: the pod its node agent
	// holds at the lease's memory. For a lease that holds a queue, "node" is
	// the node the pod is on.
	TypePlaced = "dev.dispatchyard.lease.placed"
)

// The outcomes of a step.
const (
	Succeeded = "succeeded"
	Failed    = "failed"
)

// The reasons a lease is released.
const (
	ReasonReleased = "released"
	ReasonLapsed   = "lapsed"
	// ReasonOwner is a lease its owner released, on being asked.
	ReasonOwner = "released by its owner"
	// ReasonSilent is what the owner is asked about when the session
	// holding a lease stops its heartbeats.
	ReasonSilent = "its agent's heartbeats stopped"
)

// schemaVersion is the version of the events' data.
const schemaVersion = 1

const (
	source = "/leases"
	// brokerActor is the actor of the moves the broker makes by itself.
	brokerActor = "broker"
	// runnerActor is what the actor of a runner's events starts with; its
	// name follows.
	runnerActor = "runner:"
)

// Step is the step a lease is for.
type Step struct {
	// Kind is build, test, render or model_call.
	Kind    string `json:"kind"`
	Repo    string `json:"repo"`
	Command string `json:"command"`
	// Urgency is how soon the step needs room: high, normal or low; empty
	// is normal. It orders the queue.
	Urgency string `json:"urgency,omitempty"`
	// TaskClass is what kind of task a model call is for, by which its model
	// is chosen, and Level the highest level of decision the task touches,
	// A to D; empty is not known.
	TaskClass string `json:"task_class,omitempty"`
	Level     string `json:"level,omitempty"`
	// CanWait marks a model call as able to wait for quota that would
	// otherwise go unused.
	CanWait bool `json:"can_wait,omitempty"`
}

// Change is the size of the change a step made, from the commits made
// under its lease, as its agent claims it. A nil count is unknown, never
// zero.
type Change struct {
	Commits      *uint64 `json:"commits,omitempty"`
	LinesAdded   *uint64 `json:"lines_added,omitempty"`
	LinesRemoved *uint64 `json:"lines_removed,omitempty"`
	Files        *uint64 `json:"files,omitempty"`
}

// Known reports whether c holds any count.
func (c Change) Known() bool {
	return c.Commits != nil || c.LinesAdded != nil || c.LinesRemoved != nil || c.Files != nil
}

// Amounts are how much of each thing a step needs or used. Zero is not
// known.
type Amounts struct {
	MemoryBytes uint64 `json:"memory_bytes"`
	DiskBytes   uint64 `json:"disk_bytes"`
	CPUMillis   uint64 `json:"cpu_millis"`
	Tokens      uint64 `json:"tokens"`
}

// Room is the memory and disk held on a machine for a step.
type Room struct {
	MemoryBytes uint64 `json:"memory_bytes"`
	DiskBytes   uint64 `json:"disk_bytes"`
}

// Holder is the agent session a lease is for, and the person it belongs
// to.
type Holder struct {
	Customer  eventlog.CustomerID
	SessionID string
	Agent     string
	Owner     string
}

type requestedData struct {
	LeaseID   string  `json:"lease_id"`
	SessionID string  `json:"session_id"`
	Agent     string  `json:"agent"`
	Owner     string  `json:"owner"`
	Step      Step    `json:"step"`
	Estimate  Amounts `json:"estimate"`
	// StartHash is the SHA-256 of the lease's start token, in hex, if it
	// was requested with one.
	StartHash string `json:"start_hash,omitempty"`
}

type reasonData struct {
	LeaseID string `json:"lease_id"`
	Reason  string `json:"reason"`
}

type grantedData struct {
	LeaseID  string    `json:"lease_id"`
	Machine  string    `json:"machine"`
	Account  string    `json:"account"`
	LapsesAt time.Time `json:"lapses_at"`
	Room     *Room     `json:"room,omitempty"`
	Model    string    `json:"model,omitempty"`
	Explored bool      `json:"explored,omitempty"`
	// Queue says that Machine is a queue of another scheduler's.
	Queue bool `json:"queue,omitempty"`
}

type startedData struct {
	LeaseID string `json:"lease_id"`
}

type releasedData struct {
	LeaseID string  `json:"lease_id"`
	Reason  string  `json:"reason"`
	Used    Amounts `json:"used"`
}

func requested(h Holder, id string, step Step, estimate Amounts, hash string, at time.Time) eventlog.Event {
	return newEvent(h.Customer, "agent:"+h.Agent, TypeRequested, id, at, requestedData{
		LeaseID: id, SessionID: h.SessionID, Agent: h.Agent, Owner: h.Owner, Step: step, Estimate: estimate,
		StartHash: hash,
	})
}

func queued(c eventlog.CustomerID, id, reason string, at time.Time) eventlog.Event {
	return newEvent(c, brokerActor, TypeQueued, id, at, reasonData{LeaseID: id, Reason: reason})
}

func granted(c eventlog.CustomerID, id string, d decision, lapsesAt, at time.Time) eventlog.Event {
	g := grantedData{LeaseID: id, Machine: d.machine, Account: d.account, LapsesAt: lapsesAt.UTC(), Model: d.model, Explored: d.explored, Queue: d.queue}
	if d.room != (Room{}) {
		g.Room = &d.room
	}
	return newEvent(c, brokerActor, TypeGranted, id, at, g)
}

func started(c eventlog.CustomerID, actor, id string, at time.Time) eventlog.Event {
	return newEvent(c, actor, TypeStarted, id, at, startedData{LeaseID: id})
}

func released(c eventlog.CustomerID, actor, id, reason string, used Amounts, at time.Time) eventlog.Event {
	return newEvent(c, actor, TypeReleased, id, at, releasedData{LeaseID: id, Reason: reason, Used: used})
}

func takenBack(c eventlog.CustomerID, id, reason string, at time.Time) eventlog.Event {
	return newEvent(c, brokerActor, TypeTakenBack, id, at, reasonData{LeaseID: id, Reason: reason})
}

func ownerAsked(c eventlog.CustomerID, id, reason string, at time.Time) eventlog.Event {
	return newEvent(c, brokerActor, TypeOwnerAsked, id, at, reasonData{LeaseID: id, Reason: reason})
}

func kept(c eventlog.CustomerID, actor, id string, at time.Time) eventlog.Event {
	return newEvent(c, actor, TypeKept, id, at, startedData{LeaseID: id})
}

type changeData struct {
	LeaseID string `json:"lease_id"`
	Change  Change `json:"change"`
	// OverUsual is Lease.OverUsual.
	OverUsual uint64 `json:"over_usual,omitempty"`
}

type outcomeData struct {
	LeaseID string `json:"lease_id"`
	Outcome string `json:"outcome"`
}

func outcomeOf(c eventlog.CustomerID, actor, id, outcome string, at time.Time) eventlog.Event {
	return newEvent(c, actor, TypeOutcome, id, at, outcomeData{LeaseID: id, Outcome: outcome})
}

type measuredData struct {
	LeaseID         string `json:"lease_id"`
	Machine         string `json:"machine"`
	PeakMemoryBytes uint64 `json:"peak_memory_bytes"`
	WithoutCaches   bool   `json:"without_caches,omitempty"`
}

type placedData struct {
	LeaseID string `json:"lease_id"`
	Machine string `json:"machine"`
	PodUID  string `json:"pod_uid"`
	// Node is the machine the pod is on, when it is not the lease's.
	Node string `json:"node,omitempty"`
}

func placed(c eventlog.CustomerID, runner, machine, id string, pod Pod, at time.Time) eventlog.Event {
	d := placedData{LeaseID: id, Machine: machine, PodUID: pod.UID, Node: pod.Node}
	if d.Node == machine {
		d.Node = ""
	}
	return newEvent(c, runnerActor+runner, TypePlaced, id, at, d)
}

func measured(c eventlog.CustomerID, machine, id string, peak uint64, withoutCaches bool, at time.Time) eventlog.Event {
	return newEvent(c, "machine:"+machine, TypeMeasured, id, at,
		measuredData{LeaseID: id, Machine: machine, PeakMemoryBytes: peak, WithoutCaches: withoutCaches})
}

func changeClaimed(c eventlog.CustomerID, actor, id string, ch Change, over uint64, at time.Time) eventlog.Event {
	return newEvent(c, actor, TypeChangeClaimed, id, at, changeData{LeaseID: id, Change: ch, OverUsual: over})
}

func newEvent(c eventlog.CustomerID, actor, typ, subject string, at time.Time, data any) eventlog.Event {
	b, err := json.Marshal(data)
	if err != nil {
		// The data types above are plain structs that always marshal.
		panic("lease: marshal event data: " + err.Error())
	}
	return eventlog.Event{
		ID: rand.Text(), Source: source, Type: typ, Subject: subject, Time: at.UTC(),
		DataContentType: "application/json", Data: b,
		Customer: c, Actor: actor, SchemaVersion: schemaVersion,
	}
}
