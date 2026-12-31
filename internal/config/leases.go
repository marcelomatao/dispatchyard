package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/customer"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/lease"
)

// modelsEntry is one class of task in the lease policy file, as
// lease.ModelChoice has it.
type modelsEntry struct {
	Options []struct {
		Account   string  `json:"account"`
		Model     string  `json:"model"`
		Succeeded float64 `json:"succeeded"`
		Failed    float64 `json:"failed"`
		Cost      float64 `json:"cost"`
		Unsafe    bool    `json:"unsafe"`
	} `json:"options"`
	Learn   bool    `json:"learn"`
	Explore float64 `json:"explore"`
}

func (e modelsEntry) choice() lease.ModelChoice {
	c := lease.ModelChoice{Learn: e.Learn, Explore: e.Explore}
	for _, o := range e.Options {
		c.Models = append(c.Models, lease.ModelOption{Account: o.Account, Model: o.Model, Cost: o.Cost, Unsafe: o.Unsafe,
			Evaluated: lease.Record{Succeeded: o.Succeeded, Failed: o.Failed}})
	}
	return c
}

// floorEntry is one kind's floor in the lease policy file.
type floorEntry struct {
	MemoryBytes uint64 `json:"memory_bytes"`
	DiskBytes   uint64 `json:"disk_bytes"`
}

// leasePolicyFile is the JSON form of the lease policy file. Absent keys
// keep lease.DefaultPolicy's values.
type leasePolicyFile struct {
	Floors            map[string]floorEntry  `json:"floors"`
	TightAtPercent    *int                   `json:"tight_at_percent"`
	EasedAtPercent    *int                   `json:"eased_at_percent"`
	LeasesPerAgent    *int                   `json:"leases_per_agent"`
	LeasesPerCustomer *int                   `json:"leases_per_customer"`
	EstimateTimes     *int                   `json:"estimate_times"`
	QueuedPerAgent    *int                   `json:"queued_per_agent"`
	QueuedPerCustomer *int                   `json:"queued_per_customer"`
	StaleAfterSeconds *int                   `json:"stale_after_seconds"`
	LearnedSizes      []string               `json:"learned_sizes"`
	LearnedPlacement  []string               `json:"learned_placement"`
	LearnedQuota      bool                   `json:"learned_quota"`
	Models            map[string]modelsEntry `json:"models"`
	Customers         map[string]limitsEntry `json:"customers"`
	Queues            map[string]queueEntry  `json:"queues"`
}

// queueEntry is one queue of another scheduler in the lease policy file.
type queueEntry struct {
	Kinds     []string `json:"kinds"`
	Customers []string `json:"customers"`
}

// queue checks the entry of the queue called name and returns the queue.
func (e queueEntry) queue(probs *problems, where, name string) lease.Queue {
	q := lease.Queue{Kinds: e.Kinds}
	for _, c := range e.Customers {
		if !customer.ValidID(eventlog.CustomerID(c)) {
			probs.invalidf("%s: queues: %s: %q is not a customer's id", where, name, c)
		}
		q.Customers = append(q.Customers, eventlog.CustomerID(c))
	}
	return q
}

// limitsEntry is one customer's own limits in the lease policy file.
type limitsEntry struct {
	LeasesPerAgent    *int `json:"leases_per_agent"`
	LeasesPerCustomer *int `json:"leases_per_customer"`
	QueuedPerAgent    *int `json:"queued_per_agent"`
	QueuedPerCustomer *int `json:"queued_per_customer"`
}

// limits checks customer c's entry and returns its limits.
func (e limitsEntry) limits(probs *problems, where, c string) lease.Limits {
	if !customer.ValidID(eventlog.CustomerID(c)) {
		probs.invalidf("%s: customers: %q is not a customer's id", where, c)
	}
	var out lease.Limits
	for name, set := range map[string]struct {
		from *int
		to   *int
	}{
		"leases_per_agent": {e.LeasesPerAgent, &out.PerAgent}, "leases_per_customer": {e.LeasesPerCustomer, &out.PerCustomer},
		"queued_per_agent": {e.QueuedPerAgent, &out.QueuedPerAgent}, "queued_per_customer": {e.QueuedPerCustomer, &out.QueuedPerCustomer},
	} {
		switch {
		case set.from == nil:
		case *set.from < 1: // a zero would read as the limit for everyone
			probs.invalidf("%s: customers: %s: %s is %d; want 1 or more", where, c, name, *set.from)
		default:
			*set.to = *set.from
		}
	}
	return out
}

// LoadLeasePolicy reads what admission decides by from the JSON file at
// path, or returns lease.DefaultPolicy when path is empty. The file is an
// object with any of the keys "floors" (by kind of step, "build", "test",
// "render" or "model_call", an object with "memory_bytes" and
// "disk_bytes"), "tight_at_percent" and "eased_at_percent" (the bands of a
// machine's use, eased below tight), "leases_per_agent" and
// "leases_per_customer" (leases holding room at once), "estimate_times"
// (how many times its floor a step's estimate may be), and
// "queued_per_agent" and "queued_per_customer" (leases waiting at once, with
// the calls that "learned_quota" may hold back counted apart),
// and "stale_after_seconds" (how old a machine's last report may be for a
// grant on it), and "learned_sizes" (the kinds of step whose learned sizes
// are used in place of their floors, none by default),
// "learned_placement" (the kinds that go where they ran best, none by
// default) and "learned_quota" (whether model calls marked as able to wait
// are held back for quota that would go unused, false by default), and
// "models" (by class of task, the models the broker chooses from for its
// model calls: an object with "options", each with "account", "model",
// "succeeded", "failed", "cost" and "unsafe", and "learn" and "explore"), and "customers" (by customer, an
// object with those of the four limits, on leases and on those queued, that
// differ for it), and "queues" (by name, the queues of another scheduler,
// such as Kueue's, that steps go to in place of a machine: an object with
// "kinds" and, for some customers' steps alone, "customers").
// A key left out keeps its default. Keys and kinds
// match exactly, and anything unknown is an error, which wraps ErrInvalid.
func LoadLeasePolicy(path string) (lease.Policy, error) {
	p := lease.DefaultPolicy()
	if path == "" {
		return p, nil
	}
	b, err := readSmallFile(path)
	if err != nil {
		return lease.Policy{}, err
	}
	where := "lease_policy_file " + path
	var top map[string]json.RawMessage
	if err := json.Unmarshal(b, &top); err != nil {
		return lease.Policy{}, fmt.Errorf("%w: %s: %w", ErrInvalid, where, err)
	}
	var probs problems
	checkKeys(&probs, where, top, []string{"floors", "tight_at_percent", "eased_at_percent",
		"leases_per_agent", "leases_per_customer", "estimate_times", "queued_per_agent", "queued_per_customer",
		"stale_after_seconds", "learned_sizes", "learned_placement", "learned_quota", "models", "customers", "queues"})
	if len(probs) > 0 {
		return lease.Policy{}, errors.Join(probs...)
	}
	var f leasePolicyFile
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&f); err != nil {
		return lease.Policy{}, fmt.Errorf("%w: %s: %w", ErrInvalid, where, err)
	}
	for kind, fl := range f.Floors {
		if !slices.Contains(lease.Kinds(), kind) {
			probs.invalidf("%s: floors: unknown kind %q; the kinds are %v", where, kind, lease.Kinds())
			continue
		}
		p.Floors[kind] = lease.Amounts{MemoryBytes: fl.MemoryBytes, DiskBytes: fl.DiskBytes}
	}
	if f.TightAtPercent != nil {
		p.EnterTight = float64(*f.TightAtPercent) / 100
	}
	if f.EasedAtPercent != nil {
		p.LeaveTight = float64(*f.EasedAtPercent) / 100
	}
	if f.LeasesPerAgent != nil {
		p.PerAgent = *f.LeasesPerAgent
	}
	if f.LeasesPerCustomer != nil {
		p.PerCustomer = *f.LeasesPerCustomer
	}
	if f.EstimateTimes != nil {
		p.EstimateTimes = *f.EstimateTimes
	}
	if f.QueuedPerAgent != nil {
		p.QueuedPerAgent = *f.QueuedPerAgent
	}
	if f.QueuedPerCustomer != nil {
		p.QueuedPerCustomer = *f.QueuedPerCustomer
	}
	if f.StaleAfterSeconds != nil {
		p.StaleAfter = time.Duration(*f.StaleAfterSeconds) * time.Second
	}
	for class, e := range f.Models {
		if p.Models == nil {
			p.Models = map[string]lease.ModelChoice{}
		}
		p.Models[class] = e.choice()
	}
	for c, e := range f.Customers {
		if p.Customers == nil {
			p.Customers = map[eventlog.CustomerID]lease.Limits{}
		}
		p.Customers[eventlog.CustomerID(c)] = e.limits(&probs, where, c)
	}
	for name, e := range f.Queues {
		if p.Queues == nil {
			p.Queues = map[string]lease.Queue{}
		}
		p.Queues[name] = e.queue(&probs, where, name)
	}
	p.LearnedSizes, p.LearnedPlacement, p.LearnedQuota = f.LearnedSizes, f.LearnedPlacement, f.LearnedQuota
	if len(probs) > 0 {
		return lease.Policy{}, errors.Join(probs...)
	}
	if err := p.Check(); err != nil {
		return lease.Policy{}, fmt.Errorf("%w: %s: %w", ErrInvalid, where, err)
	}
	return p, nil
}
