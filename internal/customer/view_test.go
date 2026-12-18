package customer

import (
	"bytes"
	"errors"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/store/memory"
	"github.com/marcelomatao/dispatchyard/internal/views"
)

var viewNow = time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)

// registryOf returns a registry's log holding the customers created, in
// order, by root.
func registryOf(t *testing.T, ids ...eventlog.CustomerID) *memory.Store {
	t.Helper()
	store := memory.New()
	for i, id := range ids {
		e, err := newEvent(Registry, CreatedType, Customer{
			ID: id, CreatedAt: viewNow.Add(time.Duration(i) * time.Minute), CreatedBy: "root",
		})
		if err != nil {
			t.Fatal(err)
		}
		head, err := store.Head(t.Context(), Registry)
		if err != nil {
			t.Fatal(err)
		}
		if err := store.Append(t.Context(), head, []eventlog.Event{e.Seal(head)}); err != nil {
			t.Fatal(err)
		}
	}
	return store
}

func viewOf(t *testing.T, store *memory.Store) *View {
	t.Helper()
	r := views.New(store, Registry, NewView)
	if err := r.CatchUp(t.Context()); err != nil {
		t.Fatal(err)
	}
	var out *View
	r.Read(func(v *View, _ eventlog.Anchor) { out = v })
	return out
}

func TestViewKeepsTheCreatedCustomersInOrder(t *testing.T) {
	v := viewOf(t, registryOf(t, "globex", "acme"))
	got := v.Customers()
	if len(got) != 2 || got[0].ID != "globex" || got[1].ID != "acme" {
		t.Fatalf("Customers() = %+v, want globex then acme", got)
	}
	want := Customer{ID: "acme", CreatedAt: viewNow.Add(time.Minute), CreatedBy: "root"}
	if c, ok := v.Customer("acme"); !ok || c != want {
		t.Errorf("Customer(acme) = %+v, %v, want %+v", c, ok, want)
	}
	if _, ok := v.Customer("initech"); ok {
		t.Error("a customer never created was found")
	}
}

func TestViewSnapshotRestore(t *testing.T) {
	store := registryOf(t, "acme", "globex")
	snap, err := viewOf(t, store).Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	again, err := viewOf(t, store).Snapshot()
	if err != nil || !bytes.Equal(snap, again) {
		t.Fatalf("replaying the same log gave another state: %v", err)
	}
	v := NewView()
	if err := v.Restore(snap); err != nil {
		t.Fatal(err)
	}
	back, err := v.Snapshot()
	if err != nil || !bytes.Equal(snap, back) {
		t.Errorf("restore lost state:\n got %s\nwant %s", back, snap)
	}
	if err := NewView().Restore([]byte("{")); err == nil {
		t.Error("a broken snapshot was restored")
	}
}

func TestViewRefusesALogThatDisagreesWithItself(t *testing.T) {
	events, err := registryOf(t, "acme").Read(t.Context(), Registry, 1, 10)
	if err != nil {
		t.Fatal(err)
	}
	created := events[0]
	v := NewView()
	if err := v.Apply(created); err != nil {
		t.Fatal(err)
	}
	if err := v.Apply(created); !errors.Is(err, ErrMalformed) {
		t.Errorf("a customer created twice = %v, want ErrMalformed", err)
	}
	other := created
	other.Subject = "globex"
	if err := NewView().Apply(other); !errors.Is(err, ErrMalformed) {
		t.Errorf("an event whose data names another customer = %v, want ErrMalformed", err)
	}
	other = created
	other.Type = "dev.dispatchyard.other"
	if err := NewView().Apply(other); err != nil {
		t.Errorf("an event of another type = %v, want it left alone", err)
	}
}
