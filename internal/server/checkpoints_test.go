package server

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/marcelomatao/dispatchyard/internal/checkpoint"
	"github.com/marcelomatao/dispatchyard/internal/customer"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/identity/role"
	"github.com/marcelomatao/dispatchyard/internal/store/memory"
)

// listedCustomers is a grpctransport.Customers that lists fixed customers.
type listedCustomers struct {
	ids []eventlog.CustomerID
	err error
}

func (l listedCustomers) Create(context.Context, role.Identity, eventlog.CustomerID) (customer.Customer, error) {
	return customer.Customer{}, errors.New("not here")
}

func (l listedCustomers) List(context.Context) ([]customer.Customer, error) {
	out := make([]customer.Customer, len(l.ids))
	for i, id := range l.ids {
		out[i] = customer.Customer{ID: id}
	}
	return out, l.err
}

func (l listedCustomers) Exists(context.Context, eventlog.CustomerID) (bool, error) {
	return false, nil
}

// Every customer's log is checkpointed, and so is the registry's own log of
// the customers created, which is a log like any other.
func TestCheckpointedLogsAreTheRegistryAndEveryCustomer(t *testing.T) {
	logs := checkpointedLogs(listedCustomers{ids: []eventlog.CustomerID{"local", "acme"}})
	got, err := logs(t.Context())
	if err != nil || fmt.Sprint(got) != fmt.Sprint([]eventlog.CustomerID{customer.Registry, "local", "acme"}) {
		t.Errorf("logs = %v, %v; want the registry, local and acme", got, err)
	}
	if _, err := checkpointedLogs(listedCustomers{err: errors.New("unreadable")})(t.Context()); err == nil {
		t.Error("a list that fails: no error")
	}
}

// With no signing key, or no log, nothing runs and stopping is a no-op.
func TestCheckpointsStartWithoutAKeyOrALogDoesNothing(t *testing.T) {
	signer, err := checkpoint.GenerateKey(t.TempDir(), "k")
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		c   Checkpoints
		log eventlog.Store
	}{
		"no key": {Checkpoints{Store: checkpoint.NewMemoryStore()}, memory.New()},
		"no log": {Checkpoints{Signer: signer, Store: checkpoint.NewMemoryStore()}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			stop, err := tc.c.start(t.Context(), checkpointDeps{log: tc.log, customers: listedCustomers{}})
			if err != nil {
				t.Fatal(err)
			}
			stop()
		})
	}
}

func TestCheckpointsStartRefusesAKeyWithNoStore(t *testing.T) {
	signer, err := checkpoint.GenerateKey(t.TempDir(), "k")
	if err != nil {
		t.Fatal(err)
	}
	c := Checkpoints{Signer: signer}
	if _, err := c.start(t.Context(), checkpointDeps{log: memory.New(), customers: listedCustomers{}}); err == nil {
		t.Error("a signing key with no store: no error")
	}
	c = Checkpoints{Signer: signer, Store: checkpoint.NewMemoryStore(), Policy: checkpoint.Policy{Interval: -1}}
	if _, err := c.start(t.Context(), checkpointDeps{log: memory.New(), customers: listedCustomers{}}); err == nil {
		t.Error("a bad policy: no error")
	}
}
