package resource

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/views"
)

// MachineRoom is a machine's latest report, and when and by whom it was
// made.
type MachineRoom struct {
	Machine
	ReportedAt time.Time `json:"reported_at"`
	ReportedBy string    `json:"reported_by"`
}

// AccountRoom is a model account's latest report, and when and by whom it
// was made.
type AccountRoom struct {
	Account
	ReportedAt time.Time `json:"reported_at"`
	ReportedBy string    `json:"reported_by"`
}

// Room is what is left of the quota until it resets: none once Used
// passes Limit.
func (q Quota) Room() uint64 {
	if q.Used >= q.Limit {
		return 0
	}
	return q.Limit - q.Used
}

// View is one customer's machines and model accounts, each as its latest
// report gives it. Make one with NewView. It is a views.View: it changes
// only by Apply.
type View struct {
	machines map[string]MachineRoom
	accounts map[string]AccountRoom
}

var _ views.View = (*View)(nil)

// NewView returns an empty view.
func NewView() *View {
	return &View{machines: make(map[string]MachineRoom), accounts: make(map[string]AccountRoom)}
}

// Apply changes the view by one event. Events of other kinds leave it as
// it was. A report of its own that it cannot read, or that could not have
// been made, is an error: the log disagrees with itself.
func (v *View) Apply(e eventlog.Event) error {
	switch e.Type {
	case TypeMachineReported:
		var m Machine
		if err := decode(e, &m); err != nil {
			return err
		}
		if err := m.check(); err != nil {
			return fmt.Errorf("resource: the log holds a report that cannot be made: %w", err)
		}
		v.machines[m.Name] = MachineRoom{Machine: m, ReportedAt: e.Time, ReportedBy: e.Actor}
	case TypeAccountReported:
		var a Account
		if err := decode(e, &a); err != nil {
			return err
		}
		if err := a.check(); err != nil {
			return fmt.Errorf("resource: the log holds a report that cannot be made: %w", err)
		}
		if a.Gone {
			delete(v.accounts, a.Name)
			return nil
		}
		v.accounts[a.Name] = AccountRoom{Account: a, ReportedAt: e.Time, ReportedBy: e.Actor}
	}
	return nil
}

// decode reads e's data into d, strictly.
func decode(e eventlog.Event, d any) error {
	if e.SchemaVersion != schemaVersion {
		return fmt.Errorf("resource: %s has data schema version %d; this build reads %d",
			e.Type, e.SchemaVersion, schemaVersion)
	}
	dec := json.NewDecoder(bytes.NewReader(e.Data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(d); err != nil {
		return fmt.Errorf("resource: read %s data: %w", e.Type, err)
	}
	return nil
}

// Machine returns the machine called name, as it last reported.
func (v *View) Machine(name string) (MachineRoom, bool) {
	m, ok := v.machines[name]
	return clonedMachine(m), ok
}

// Machines returns every machine that has reported, by name.
func (v *View) Machines() []MachineRoom {
	out := make([]MachineRoom, 0, len(v.machines))
	for _, name := range slices.Sorted(maps.Keys(v.machines)) {
		out = append(out, clonedMachine(v.machines[name]))
	}
	return out
}

// Account returns the model account called name, as it last reported. One
// that is gone is not found.
func (v *View) Account(name string) (AccountRoom, bool) {
	a, ok := v.accounts[name]
	return clonedAccount(a), ok
}

// Accounts returns every model account that has reported and is not gone,
// by name.
func (v *View) Accounts() []AccountRoom {
	out := make([]AccountRoom, 0, len(v.accounts))
	for _, name := range slices.Sorted(maps.Keys(v.accounts)) {
		out = append(out, clonedAccount(v.accounts[name]))
	}
	return out
}

func clonedMachine(m MachineRoom) MachineRoom {
	m.GPUs, m.Steps = slices.Clone(m.GPUs), slices.Clone(m.Steps)
	return m
}

func clonedAccount(a AccountRoom) AccountRoom { a.Quotas = slices.Clone(a.Quotas); return a }

type snapshot struct {
	Machines []MachineRoom `json:"machines"`
	Accounts []AccountRoom `json:"accounts"`
}

// Snapshot returns the whole state.
func (v *View) Snapshot() ([]byte, error) {
	return json.Marshal(snapshot{Machines: v.Machines(), Accounts: v.Accounts()})
}

// Restore replaces the state with one Snapshot returned.
func (v *View) Restore(b []byte) error {
	var snap snapshot
	if err := json.Unmarshal(b, &snap); err != nil {
		return fmt.Errorf("resource: restore: %w", err)
	}
	machines := make(map[string]MachineRoom, len(snap.Machines))
	for _, m := range snap.Machines {
		if _, ok := machines[m.Name]; ok {
			return errors.New("resource: restore: a machine is in the snapshot twice")
		}
		machines[m.Name] = m
	}
	accounts := make(map[string]AccountRoom, len(snap.Accounts))
	for _, a := range snap.Accounts {
		if _, ok := accounts[a.Name]; ok {
			return errors.New("resource: restore: an account is in the snapshot twice")
		}
		accounts[a.Name] = a
	}
	v.machines, v.accounts = machines, accounts
	return nil
}
