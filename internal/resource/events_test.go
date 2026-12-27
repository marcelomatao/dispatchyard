package resource

import (
	"strings"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
)

const acme eventlog.CustomerID = "acme"

var t0 = time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC)

const gib = 1 << 30

func builder() Machine {
	return Machine{
		Name:   "builder-1",
		Memory: Amount{Total: 64 * gib, Free: 40 * gib},
		Disk:   Amount{Total: 1000 * gib, Free: 600 * gib},
		CPU:    Amount{Total: 16000, Free: 9000},
		GPUs:   []GPU{{Name: "gpu0", Memory: Amount{Total: 24 * gib, Free: 20 * gib}}},
	}
}

func account() Account {
	return Account{
		Name: "anthropic-main", Provider: "anthropic",
		Quotas: []Quota{
			{Name: "tokens per day", Limit: 5_000_000, Used: 1_200_000, ResetsAt: t0.Add(15 * time.Hour)},
			{Name: "requests per minute", Limit: 4000, Used: 120, ResetsAt: t0.Add(time.Minute)},
		},
	}
}

func TestEventsAreValid(t *testing.T) {
	m, err := MachineReported(acme, "node:builder-1", builder(), t0)
	if err != nil {
		t.Fatal(err)
	}
	a, err := AccountReported(acme, "broker", account(), t0)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range []eventlog.Event{m, a} {
		if err := e.Validate(); err != nil {
			t.Errorf("%s: %v", e.Type, err)
		}
		if e.Customer != acme || e.Subject == "" || e.DataContentType != "application/json" || e.SchemaVersion != 1 {
			t.Errorf("%s: customer %q, subject %q, content type %q, schema %d",
				e.Type, e.Customer, e.Subject, e.DataContentType, e.SchemaVersion)
		}
	}
	if m.Type != TypeMachineReported || m.Subject != "builder-1" || a.Type != TypeAccountReported || a.Subject != "anthropic-main" {
		t.Errorf("types and subjects: %s %s, %s %s", m.Type, m.Subject, a.Type, a.Subject)
	}
}

// The data of each event is the documented JSON, which other readers of
// the log rely on.
func TestEventDataIsTheDocumentedJSON(t *testing.T) {
	m, err := MachineReported(acme, "node:small", Machine{
		Name: "small", Memory: Amount{Total: 8, Free: 2}, Disk: Amount{Total: 100, Free: 50},
		CPU: Amount{Total: 4000, Free: 1000},
	}, t0)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"machine":"small","memory":{"total":8,"free":2},"disk":{"total":100,"free":50},` +
		`"cpu_millis":{"total":4000,"free":1000},"gpus":[]}`
	if string(m.Data) != want {
		t.Errorf("machine data\n got %s\nwant %s", m.Data, want)
	}
	a, err := AccountReported(acme, "broker", Account{Name: "or", Provider: "openrouter",
		Quotas: []Quota{{Name: "credits", Limit: 100, Used: 30, ResetsAt: t0}}}, t0)
	if err != nil {
		t.Fatal(err)
	}
	want = `{"account":"or","provider":"openrouter","quotas":[{"name":"credits","limit":100,"used":30,` +
		`"resets_at":"2026-12-22T09:00:00Z"}]}`
	if string(a.Data) != want {
		t.Errorf("account data\n got %s\nwant %s", a.Data, want)
	}
	for want, a := range map[string]Account{
		`{"account":"or","provider":"openrouter","quotas":[]}`:                    {Name: "or", Provider: "openrouter"},
		`{"account":"or","provider":"openrouter","quotas":[],"gone":true}`:        {Name: "or", Provider: "openrouter", Gone: true},
		`{"account":"or","provider":"openrouter","quotas":[],"broker_only":true}`: {Name: "or", Provider: "openrouter", BrokerOnly: true},
	} {
		if e, err := AccountReported(acme, "broker", a, t0); err != nil || string(e.Data) != want {
			t.Errorf("account data\n got %s, %v\nwant %s", e.Data, err, want)
		}
	}
}

// A report's steps are in the event by lease, and a reader of the view
// cannot change them there.
func TestAReportHoldsItsStepsMemory(t *testing.T) {
	m := builder()
	m.Steps = []StepUse{{LeaseID: "lse_b", MemoryBytes: 7}, {LeaseID: "lse_a", MemoryBytes: 5}}
	e, err := MachineReported(acme, "machine:builder-1", m, t0)
	if err != nil {
		t.Fatal(err)
	}
	want := `"steps":[{"lease_id":"lse_a","memory_bytes":5},{"lease_id":"lse_b","memory_bytes":7}]}`
	if !strings.HasSuffix(string(e.Data), want) {
		t.Errorf("machine data %s, want it to end %s", e.Data, want)
	}
	v := NewView()
	if err := v.Apply(e); err != nil {
		t.Fatal(err)
	}
	got, _ := v.Machine("builder-1")
	got.Steps[0].MemoryBytes = 99
	if again, _ := v.Machine("builder-1"); again.Steps[0].MemoryBytes != 5 {
		t.Errorf("the view's steps were changed through its answer: %+v", again.Steps)
	}
}
