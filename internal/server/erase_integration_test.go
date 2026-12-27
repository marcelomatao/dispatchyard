//go:build integration

package server

import (
	"errors"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/customer"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/identity/role"
	"github.com/marcelomatao/dispatchyard/internal/sealing"
	"github.com/marcelomatao/dispatchyard/internal/store/memory"
)

// A cluster finishes a removal of a customer who has no registered agent.
func TestIntegrationClusterFinishesRemovals(t *testing.T) {
	const c = eventlog.CustomerID("shop")
	store, keys := memory.New(), testKeys(t)
	customers, err := customer.NewService(store, customer.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := customers.Create(t.Context(), role.NewIdentity("root", role.LevelD, role.Admin), c); err != nil {
		t.Fatal(err)
	}
	if err := keys.EnsureKey(t.Context(), c); err != nil {
		t.Fatal(err)
	}
	head, err := store.Head(t.Context(), c)
	if err != nil {
		t.Fatal(err)
	}
	e := eventlog.Event{ID: "evt_1", Source: "/test", Type: sealing.KeyDestroyedType, Time: time.Now().UTC(), Customer: c, Actor: "operator", SchemaVersion: 1}
	if err := store.Append(t.Context(), head, []eventlog.Event{e.Seal(head)}); err != nil {
		t.Fatal(err)
	}
	startClusterWith(t, AgentSessions{Store: store, Keys: keys})
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if err := keys.EnsureKey(t.Context(), c); errors.Is(err, sealing.ErrKeyDestroyed) {
			return
		} else if time.Now().After(deadline) {
			t.Fatalf("the key is still there: %v", err)
		}
	}
}
