package customer

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/identity/role"
	"github.com/marcelomatao/dispatchyard/internal/sealing"
	"github.com/marcelomatao/dispatchyard/internal/store/memory"
)

var (
	testNow = time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)
	admin   = role.NewIdentity("root@example.com", 0, role.Admin)
)

type fixture struct {
	store *memory.Store
	keys  *sealing.Keyring
	svc   *Service
}

func newFixture(t *testing.T, configured ...eventlog.CustomerID) *fixture {
	t.Helper()
	m, err := sealing.GenerateMasterKey(filepath.Join(t.TempDir(), "master.key"))
	if err != nil {
		t.Fatal(err)
	}
	f := &fixture{store: memory.New(), keys: sealing.NewKeyring(m, sealing.NewMemoryKeyStore())}
	f.svc, err = NewService(f.store, Options{
		Clock: func() time.Time { return testNow }, Configured: configured, Keys: f.keys,
	})
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *fixture) events(t *testing.T, c eventlog.CustomerID) []eventlog.Event {
	t.Helper()
	events, err := f.store.Read(t.Context(), c, 1, 100)
	if err != nil {
		t.Fatal(err)
	}
	return events
}

// A created customer is in the registry's log, has its own key, and its
// own log starts with an event that says who created it.
func TestCreateRecordsTheCustomerWithItsKeyAndLog(t *testing.T) {
	f := newFixture(t, "local")
	got, err := f.svc.Create(t.Context(), admin, "acme")
	if err != nil {
		t.Fatal(err)
	}
	want := Customer{ID: "acme", CreatedAt: testNow, CreatedBy: "root@example.com"}
	if got != want {
		t.Errorf("Create = %+v, want %+v", got, want)
	}
	reg := f.events(t, Registry)
	if len(reg) != 1 || reg[0].Type != CreatedType || reg[0].Subject != "acme" ||
		reg[0].Actor != "person:root@example.com" {
		t.Fatalf("the registry's log = %+v, want one %s of acme by the admin", reg, CreatedType)
	}
	own := f.events(t, "acme")
	if len(own) != 1 || own[0].Type != OpenedType || own[0].Subject != "acme" {
		t.Fatalf("acme's log = %+v, want it opened by one %s", own, OpenedType)
	}
	if _, err := f.keys.Decrypt(t.Context(), "acme", "r", []byte("x"), nil); errors.Is(err, sealing.ErrNoKey) {
		t.Error("acme has no key")
	}

	list, err := f.svc.List(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	wantList := []Customer{{ID: "local", Configured: true}, want}
	if len(list) != 2 || list[0] != wantList[0] || list[1] != wantList[1] {
		t.Errorf("List = %+v, want %+v", list, wantList)
	}
	for _, c := range []eventlog.CustomerID{"local", "acme"} {
		if ok, err := f.svc.Exists(t.Context(), c); err != nil || !ok {
			t.Errorf("Exists(%s) = %v, %v, want true", c, ok, err)
		}
	}
	if ok, err := f.svc.Exists(t.Context(), "globex"); err != nil || ok {
		t.Errorf("Exists(globex) = %v, %v, want false", ok, err)
	}
}

func TestCreateRefuses(t *testing.T) {
	f := newFixture(t, "local")
	if _, err := f.svc.Create(t.Context(), admin, "acme"); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name string
		who  role.Identity
		id   eventlog.CustomerID
		want error
	}{
		{"an operator", role.NewIdentity("op", role.LevelD, role.Operator), "globex", ErrForbidden},
		{"a viewer", role.NewIdentity("v", 0, role.Viewer), "globex", ErrForbidden},
		{"an admin with no name", role.NewIdentity("", 0, role.Admin), "globex", ErrForbidden},
		{"a customer created already", admin, "acme", ErrExists},
		{"a customer the settings name", admin, "local", ErrExists},
		{"an empty id", admin, "", ErrInvalid},
		{"upper case", admin, "Acme", ErrInvalid},
		{"a leading digit", admin, "1acme", ErrInvalid},
		{"a leading hyphen", admin, "-acme", ErrInvalid},
		{"a trailing hyphen", admin, "acme-", ErrInvalid},
		{"the registry's own log", admin, Registry, ErrInvalid},
		{"a space", admin, "ac me", ErrInvalid},
		{"64 characters", admin, eventlog.CustomerID("a" + strings.Repeat("b", 63)), ErrInvalid},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := f.svc.Create(t.Context(), tc.who, tc.id); !errors.Is(err, tc.want) {
				t.Errorf("Create = %v, want %v", err, tc.want)
			}
		})
	}
	if got := f.events(t, Registry); len(got) != 1 {
		t.Errorf("the refusals recorded %d events", len(got)-1)
	}
	if _, err := f.svc.Create(t.Context(), admin, eventlog.CustomerID("a"+strings.Repeat("b", 62))); err != nil {
		t.Errorf("a 63-character id was refused: %v", err)
	}
}

// A customer whose key was destroyed is not created again.
func TestCreateRefusesACustomerWhoseKeyWasDestroyed(t *testing.T) {
	f := newFixture(t)
	if err := f.keys.DestroyKey(t.Context(), "acme"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Create(t.Context(), admin, "acme"); !errors.Is(err, sealing.ErrKeyDestroyed) {
		t.Errorf("Create = %v, want ErrKeyDestroyed", err)
	}
	if got := f.events(t, Registry); len(got) != 0 {
		t.Errorf("the refusal recorded %d events", len(got))
	}
}

// A customer whose log has events already keeps it as it is.
func TestCreateKeepsALogThatHasEvents(t *testing.T) {
	f := newFixture(t)
	e := eventlog.Event{
		ID: "evt_1", Source: "/test", Type: "dev.dispatchyard.test", Subject: "x", Time: testNow,
		DataContentType: "application/json", Data: []byte("{}"), Customer: "acme", Actor: "test",
		SchemaVersion: 1,
	}
	if err := f.store.Append(t.Context(), eventlog.Anchor{}, []eventlog.Event{e.Seal(eventlog.Anchor{})}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Create(t.Context(), admin, "acme"); err != nil {
		t.Fatal(err)
	}
	if got := f.events(t, "acme"); len(got) != 1 || got[0].ID != "evt_1" {
		t.Errorf("acme's log = %+v, want it as it was", got)
	}
}

// Two services on one log decide from it: a customer is created once.
func TestTwoServicesOnOneLogCreateOnce(t *testing.T) {
	f := newFixture(t)
	other, err := NewService(f.store, Options{Clock: func() time.Time { return testNow }})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.Create(t.Context(), admin, "acme"); err != nil {
		t.Fatal(err)
	}
	if _, err := other.Create(t.Context(), admin, "acme"); !errors.Is(err, ErrExists) {
		t.Errorf("the second service's Create = %v, want ErrExists", err)
	}
	list, err := other.List(t.Context())
	if err != nil || len(list) != 1 || list[0].ID != "acme" {
		t.Errorf("the second service's List = %+v, %v", list, err)
	}
}

func TestNewServiceRefusesTheRegistryAsAConfiguredCustomer(t *testing.T) {
	if _, err := NewService(memory.New(), Options{Configured: []eventlog.CustomerID{"a", Registry}}); err == nil {
		t.Error("NewService took the registry's log as a customer")
	}
}
