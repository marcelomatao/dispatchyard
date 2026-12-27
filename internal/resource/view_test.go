package resource

import (
	"reflect"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
)

func mustMachine(t *testing.T, c eventlog.CustomerID, actor string, m Machine, at time.Time) eventlog.Event {
	t.Helper()
	e, err := MachineReported(c, actor, m, at)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func mustAccount(t *testing.T, c eventlog.CustomerID, actor string, a Account, at time.Time) eventlog.Event {
	t.Helper()
	e, err := AccountReported(c, actor, a, at)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

// seeded is a log of reports: two machines, the first one twice, and one
// account twice, with an event of another kind between them.
func seeded(t *testing.T) []eventlog.Event {
	t.Helper()
	later := builder()
	later.Memory.Free = 10 * gib
	later.GPUs = nil
	spent := account()
	spent.Quotas[0].Used = spent.Quotas[0].Limit + 100
	small := Machine{Name: "laptop", Memory: Amount{Total: 16 * gib, Free: 8 * gib},
		Disk: Amount{Total: 500 * gib, Free: 100 * gib}, CPU: Amount{Total: 8000, Free: 8000}}
	return []eventlog.Event{
		mustMachine(t, acme, "node:builder-1", builder(), t0),
		mustAccount(t, acme, "broker", account(), t0.Add(time.Second)),
		mustMachine(t, acme, "node:laptop", small, t0.Add(2*time.Second)),
		{ID: "x", Source: "/agent-sessions", Type: "dev.dispatchyard.agent.session.heartbeat", Subject: "s1",
			Time: t0, DataContentType: "application/json", Data: []byte(`{}`), Customer: acme, Actor: "agent:a", SchemaVersion: 1},
		mustMachine(t, acme, "node:builder-1", later, t0.Add(time.Minute)),
		mustAccount(t, acme, "broker", spent, t0.Add(2*time.Minute)),
	}
}

func applyAll(t *testing.T, v *View, events []eventlog.Event) {
	t.Helper()
	for _, e := range events {
		if err := v.Apply(e); err != nil {
			t.Fatalf("apply %s: %v", e.Type, err)
		}
	}
}

// The latest report of each machine and account is its room; earlier ones
// and events of other kinds change nothing.
func TestViewKeepsTheLatestReport(t *testing.T) {
	v := NewView()
	applyAll(t, v, seeded(t))

	got, ok := v.Machine("builder-1")
	if !ok {
		t.Fatal("builder-1 is not in the view")
	}
	want := builder()
	want.Memory.Free, want.GPUs = 10*gib, []GPU{}
	if !reflect.DeepEqual(got.Machine, want) || !got.ReportedAt.Equal(t0.Add(time.Minute)) || got.ReportedBy != "node:builder-1" {
		t.Errorf("builder-1 = %+v, want %+v reported at %v by node:builder-1", got, want, t0.Add(time.Minute))
	}
	var names []string
	for _, m := range v.Machines() {
		names = append(names, m.Name)
	}
	if !reflect.DeepEqual(names, []string{"builder-1", "laptop"}) {
		t.Errorf("machines %v, want builder-1 then laptop (by name)", names)
	}

	a, ok := v.Account("anthropic-main")
	if !ok || len(a.Quotas) != 2 || !a.ReportedAt.Equal(t0.Add(2*time.Minute)) {
		t.Fatalf("anthropic-main = %+v, %v", a, ok)
	}
	if len(v.Accounts()) != 1 {
		t.Errorf("accounts %v, want one", v.Accounts())
	}
	if _, ok := v.Machine("nowhere"); ok {
		t.Error("a machine that never reported is in the view")
	}
}

// An account with no quotas is one with no limit. One that is gone is not in
// the view, until it reports again.
func TestViewForgetsAnAccountThatIsGone(t *testing.T) {
	v := NewView()
	free := Account{Name: "router", Provider: "openrouter"}
	applyAll(t, v, []eventlog.Event{mustAccount(t, acme, "broker", account(), t0), mustAccount(t, acme, "broker", free, t0)})
	if a, ok := v.Account("router"); !ok || len(a.Quotas) != 0 {
		t.Errorf("an account with no limit = %+v, %v", a, ok)
	}
	gone := Account{Name: "anthropic-main", Provider: "anthropic", Gone: true}
	applyAll(t, v, []eventlog.Event{mustAccount(t, acme, "broker", gone, t0)})
	if a, ok := v.Account("anthropic-main"); ok || len(v.Accounts()) != 1 {
		t.Errorf("an account that is gone = %+v, %v, of %d", a, ok, len(v.Accounts()))
	}
	applyAll(t, v, []eventlog.Event{mustAccount(t, acme, "broker", account(), t0)})
	if a, ok := v.Account("anthropic-main"); !ok || len(a.Quotas) != 2 {
		t.Errorf("an account that is back = %+v, %v", a, ok)
	}
}

// Room is what is free on a machine, and what is left of each quota until
// it resets; a quota used past its limit has none.
func TestRoom(t *testing.T) {
	v := NewView()
	applyAll(t, v, seeded(t)[:3])
	a, _ := v.Account("anthropic-main")
	rooms := map[string]uint64{}
	for _, q := range a.Quotas {
		rooms[q.Name] = q.Room()
	}
	if want := map[string]uint64{"tokens per day": 3_800_000, "requests per minute": 3880}; !reflect.DeepEqual(rooms, want) {
		t.Errorf("rooms %v, want %v", rooms, want)
	}
	applyAll(t, v, seeded(t)[3:])
	a, _ = v.Account("anthropic-main")
	for _, q := range a.Quotas {
		if q.Name == "tokens per day" && q.Room() != 0 {
			t.Errorf("a quota used past its limit has room %d, want 0", q.Room())
		}
	}
}

// A report in the log that could not have been made is the log
// disagreeing with itself, and stops the view.
func TestViewRefusesAReportThatCannotBeTrue(t *testing.T) {
	bad := mustMachine(t, acme, "node:builder-1", builder(), t0)
	bad.Data = []byte(`{"machine":"builder-1","memory":{"total":1,"free":2},"disk":{"total":0,"free":0},` +
		`"cpu_millis":{"total":0,"free":0},"gpus":[]}`)
	unknown := mustAccount(t, acme, "broker", account(), t0)
	unknown.Data = []byte(`{"account":"a","provider":"p","quotas":[],"extra":1}`)
	newer := mustMachine(t, acme, "node:builder-1", builder(), t0)
	newer.SchemaVersion = 2
	for name, e := range map[string]eventlog.Event{"more free than in all": bad, "an unknown field": unknown, "another schema": newer} {
		if err := NewView().Apply(e); err == nil {
			t.Errorf("%s: Apply = nil, want an error", name)
		}
	}
}

func TestViewSnapshotRestores(t *testing.T) {
	v := NewView()
	applyAll(t, v, seeded(t))
	b, err := v.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	c := NewView()
	if err := c.Restore(b); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(c.Machines(), v.Machines()) || !reflect.DeepEqual(c.Accounts(), v.Accounts()) {
		t.Errorf("restored %+v %+v, want %+v %+v", c.Machines(), c.Accounts(), v.Machines(), v.Accounts())
	}
	// A rebuilt view and the restored one go on the same way.
	more := mustMachine(t, acme, "node:laptop", builder(), t0.Add(time.Hour))
	applyAll(t, v, []eventlog.Event{more})
	applyAll(t, c, []eventlog.Event{more})
	if !reflect.DeepEqual(c.Machines(), v.Machines()) {
		t.Error("the restored view went on differently")
	}
	if err := c.Restore([]byte(`{"machines":[{"machine":"x"},{"machine":"x"}]}`)); err == nil {
		t.Error("a snapshot with a machine twice was restored")
	}
}
