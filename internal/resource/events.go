// Package resource keeps what each customer's machines and model accounts
// have room for. A machine's node agent reports its memory, disk, processor
// and graphics cards, and a model account's plugin reports its quotas and
// when they reset. Each report is an event in the customer's log, checked
// before it is made, and View rebuilds the latest report of each from them,
// so admission and the board read the same room. The package knows no
// transport.
package resource

import (
	"cmp"
	"crypto/rand"
	"encoding/json"
	"slices"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
)

// The event types, with the JSON data each carries (schema version 1).
// Each report replaces the one before it for the same machine or account.
const (
	// TypeMachineReported is a machine's room: {"machine", "memory",
	// "disk", "cpu_millis", "gpus": [{"name", "memory"}], "steps":
	// [{"lease_id", "memory_bytes"}]}, each amount {"total", "free"},
	// memory and disk in bytes, the processor in thousandths of a core.
	// Steps is left out when no step was measured.
	TypeMachineReported = "dev.dispatchyard.resource.machine.reported"
	// TypeAccountReported is a model account's room: {"account",
	// "provider", "quotas": [{"name", "limit", "used", "resets_at"}]},
	// with resets_at RFC 3339 in UTC. No quotas means that its provider
	// sets it no limit. With "gone": true it is no account any more, and
	// is forgotten until it is reported again. With "broker_only": true,
	// agents' model calls may not use it.
	TypeAccountReported = "dev.dispatchyard.resource.account.reported"
)

// schemaVersion is the version of the events' data.
const schemaVersion = 1

const source = "/resources"

// Amount is how much of something a machine has, and how much is free.
type Amount struct {
	Total uint64 `json:"total"`
	Free  uint64 `json:"free"`
}

// GPU is one graphics card and its memory, in bytes.
type GPU struct {
	Name   string `json:"name"`
	Memory Amount `json:"memory"`
}

// Machine is a machine's room as its node agent measured it.
type Machine struct {
	Name string `json:"machine"`
	// Memory and Disk are in bytes, CPU in thousandths of a core.
	Memory Amount `json:"memory"`
	Disk   Amount `json:"disk"`
	CPU    Amount `json:"cpu_millis"`
	GPUs   []GPU  `json:"gpus"`
	// Steps is the memory each leased step measured on the machine uses.
	// A step that is missing was not measured, which does not mean it uses
	// none.
	Steps []StepUse `json:"steps,omitempty"`
}

// StepUse is the memory a leased step uses now, in bytes, without what the
// kernel can take back at once: the part of it a machine's free memory
// does not hold.
type StepUse struct {
	LeaseID     string `json:"lease_id"`
	MemoryBytes uint64 `json:"memory_bytes"`
}

// Quota is one limit of a model account: how much of it was used since it
// last reset, and when it resets next. Used may pass Limit.
type Quota struct {
	Name     string    `json:"name"`
	Limit    uint64    `json:"limit"`
	Used     uint64    `json:"used"`
	ResetsAt time.Time `json:"resets_at"`
}

// Account is a model account's room as its provider reported it: with no
// Quotas, it has no limit.
type Account struct {
	Name     string  `json:"account"`
	Provider string  `json:"provider"`
	Quotas   []Quota `json:"quotas"`
	// BrokerOnly says that only the broker's own calls may use the account,
	// never an agent's leased step.
	BrokerOnly bool `json:"broker_only,omitempty"`
	// Gone says that the account is no longer there. It has no Quotas, and
	// no View holds it.
	Gone bool `json:"gone,omitempty"`
}

// MachineReported checks m and returns the event that records it, by
// actor at at.
func MachineReported(c eventlog.CustomerID, actor string, m Machine, at time.Time) (eventlog.Event, error) {
	if err := m.check(); err != nil {
		return eventlog.Event{}, err
	}
	m.GPUs = slices.Clone(m.GPUs)
	if m.GPUs == nil {
		m.GPUs = []GPU{}
	}
	slices.SortFunc(m.GPUs, func(a, b GPU) int { return cmp.Compare(a.Name, b.Name) })
	m.Steps = slices.Clone(m.Steps)
	slices.SortFunc(m.Steps, func(a, b StepUse) int { return cmp.Compare(a.LeaseID, b.LeaseID) })
	return newEvent(c, actor, TypeMachineReported, m.Name, at, m), nil
}

// AccountReported checks a and returns the event that records it, by
// actor at at.
func AccountReported(c eventlog.CustomerID, actor string, a Account, at time.Time) (eventlog.Event, error) {
	if err := a.check(); err != nil {
		return eventlog.Event{}, err
	}
	a.Quotas = slices.Clone(a.Quotas)
	if a.Quotas == nil {
		a.Quotas = []Quota{}
	}
	for i := range a.Quotas {
		a.Quotas[i].ResetsAt = a.Quotas[i].ResetsAt.UTC()
	}
	slices.SortFunc(a.Quotas, func(x, y Quota) int { return cmp.Compare(x.Name, y.Name) })
	return newEvent(c, actor, TypeAccountReported, a.Name, at, a), nil
}

func newEvent(c eventlog.CustomerID, actor, typ, subject string, at time.Time, data any) eventlog.Event {
	b, err := json.Marshal(data)
	if err != nil {
		// The data types above are plain structs that always marshal.
		panic("resource: marshal event data: " + err.Error())
	}
	return eventlog.Event{
		ID: rand.Text(), Source: source, Type: typ, Subject: subject, Time: at.UTC(),
		DataContentType: "application/json", Data: b,
		Customer: c, Actor: actor, SchemaVersion: schemaVersion,
	}
}
