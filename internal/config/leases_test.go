package config

import (
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/lease"
)

func TestLoadLeasePolicy(t *testing.T) {
	p, err := LoadLeasePolicy("")
	if err != nil || p.EnterTight != lease.DefaultPolicy().EnterTight {
		t.Fatalf("no file: %+v, %v; want the default policy", p, err)
	}
	p, err = LoadLeasePolicy(writeFile(t, `{"floors": {"test": {"memory_bytes": 2147483648, "disk_bytes": 1073741824}},
		"tight_at_percent": 85, "eased_at_percent": 70, "leases_per_agent": 2,
		"estimate_times": 8, "queued_per_agent": 4, "queued_per_customer": 40, "stale_after_seconds": 90, "learned_sizes": ["test", "build"], "learned_placement": ["render"], "learned_quota": true,
		"models": {"code-review": {"learn": true, "explore": 0.1, "options": [{"account": "claude", "model": "m-1", "succeeded": 9, "failed": 1, "cost": 0.5}]}}}`))
	if err != nil {
		t.Fatal(err)
	}
	def := lease.DefaultPolicy()
	if p.Floors["test"] != (lease.Amounts{MemoryBytes: 2 << 30, DiskBytes: 1 << 30}) || p.Floors["build"] != def.Floors["build"] ||
		p.EnterTight != 0.85 || p.LeaveTight != 0.70 || p.PerAgent != 2 || p.PerCustomer != def.PerCustomer ||
		p.EstimateTimes != 8 || p.QueuedPerAgent != 4 || p.QueuedPerCustomer != 40 || p.StaleAfter != 90*time.Second ||
		!slices.Equal(p.LearnedSizes, []string{"test", "build"}) || !slices.Equal(p.LearnedPlacement, []string{"render"}) || !p.LearnedQuota ||
		!reflect.DeepEqual(p.Models, map[string]lease.ModelChoice{"code-review": {Learn: true, Explore: 0.1,
			Models: []lease.ModelOption{{Account: "claude", Model: "m-1", Evaluated: lease.Record{Succeeded: 9, Failed: 1}, Cost: 0.5}}}}) {
		t.Errorf("policy = %+v; want the file's values over the defaults", p)
	}
}

func TestLoadLeasePolicyOfACustomer(t *testing.T) {
	p, err := LoadLeasePolicy(writeFile(t, `{"leases_per_agent": 2, "customers": {"acme": {"leases_per_customer": 64, "queued_per_agent": 3}}}`))
	if err != nil {
		t.Fatal(err)
	}
	if want := (lease.Limits{PerCustomer: 64, QueuedPerAgent: 3}); p.Customers["acme"] != want || len(p.Customers) != 1 || p.PerAgent != 2 {
		t.Errorf("the customers' limits = %+v beside %d per agent", p.Customers, p.PerAgent)
	}
}

func TestLoadLeasePolicyWithAQueue(t *testing.T) {
	p, err := LoadLeasePolicy(writeFile(t, `{"queues": {"builders": {"kinds": ["build", "test"], "customers": ["acme"]}}}`))
	if q := p.Queues["builders"]; err != nil || len(q.Kinds) != 2 || len(q.Customers) != 1 || q.Customers[0] != "acme" {
		t.Errorf("the queues = %+v, %v", p.Queues, err)
	}
}

func TestLoadLeasePolicyRefuses(t *testing.T) {
	for name, file := range map[string]string{
		"not JSON":                     `{`,
		"an unknown key":               `{"floor": {}}`,
		"a key in other case":          `{"Floors": {}}`,
		"an unknown kind":              `{"floors": {"deploy": {"memory_bytes": 1}}}`,
		"an unknown floor key":         `{"floors": {"test": {"memory": 1}}}`,
		"eased above tight":            `{"tight_at_percent": 70, "eased_at_percent": 80}`,
		"tight past full":              `{"tight_at_percent": 110}`,
		"no lease per agent":           `{"leases_per_agent": 0}`,
		"a negative floor":             `{"floors": {"test": {"memory_bytes": -1}}}`,
		"no memory for tests":          `{"floors": {"test": {"memory_bytes": 0, "disk_bytes": 1}}}`,
		"a learned size of a call":     `{"learned_sizes": ["model_call"]}`,
		"a learned machine for a call": `{"learned_placement": ["model_call"]}`,
		"models that are all unsafe":   `{"models": {"x": {"options": [{"account": "a", "model": "m", "cost": 1, "unsafe": true}]}}}`,
		"too much exploring":           `{"models": {"x": {"explore": 0.5, "options": [{"account": "a", "model": "m", "cost": 1}]}}}`,
		"an unknown learned size":      `{"learned_sizes": ["tests"]}`,
		"no estimate":                  `{"estimate_times": 0}`,
		"no queue":                     `{"queued_per_agent": 0}`,
		"a smaller customer queue":     `{"queued_per_agent": 8, "queued_per_customer": 4}`,
		"stale at once":                `{"stale_after_seconds": 0}`,
		"a customer with no leases":    `{"customers": {"acme": {"leases_per_customer": 0}}}`,
		"a customer's smaller limit":   `{"customers": {"acme": {"leases_per_agent": 64}}}`,
		"a customer's unknown key":     `{"customers": {"acme": {"leases": 2}}}`,
		"a queue of no kind":           `{"queues": {"builders": {}}}`,
		"a queue of model calls":       `{"queues": {"builders": {"kinds": ["model_call"]}}}`,
		"a queue of no customer's":     `{"queues": {"builders": {"kinds": ["build"], "customers": ["A B"]}}}`,
		"a queue's unknown key":        `{"queues": {"builders": {"kinds": ["build"], "size": 2}}}`,
		"a customer that is no id":     `{"customers": {"Acme Inc": {"leases_per_agent": 2}}}`,
	} {
		if _, err := LoadLeasePolicy(writeFile(t, file)); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: error = %v, want ErrInvalid", name, err)
		}
	}
}

// lease_policy_file is a setting of either mode, from the file or the
// environment.
func TestLeasePolicyFileIsASetting(t *testing.T) {
	path := writeFile(t, `{"mode": "local", "data_dir": "/var/lib/dy", "lease_policy_file": "/etc/dy/leases.json"}`)
	s, err := Load(path, nil)
	if err != nil || s.LeasePolicyFile != "/etc/dy/leases.json" {
		t.Errorf("from the file: %q, %v", s.LeasePolicyFile, err)
	}
	s, err = Load("", []string{"DISPATCHYARD_MODE=local", "DISPATCHYARD_DATA_DIR=/var/lib/dy",
		"DISPATCHYARD_LEASE_POLICY_FILE=/etc/dy/other.json"})
	if err != nil || s.LeasePolicyFile != "/etc/dy/other.json" {
		t.Errorf("from the environment: %q, %v", s.LeasePolicyFile, err)
	}
}
