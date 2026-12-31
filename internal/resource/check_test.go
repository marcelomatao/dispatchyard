package resource

import (
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"
)

// A report comes from a node agent or a plugin, so it is checked before it
// becomes an event: a report that cannot be true never reaches the log.
func TestReportsAreChecked(t *testing.T) {
	machines := map[string]func(*Machine){
		"no name":                 func(m *Machine) { m.Name = "" },
		"a name with a space":     func(m *Machine) { m.Name = "builder 1" },
		"a long name":             func(m *Machine) { m.Name = strings.Repeat("a", maxName+1) },
		"more memory free":        func(m *Machine) { m.Memory.Free = m.Memory.Total + 1 },
		"more disk free":          func(m *Machine) { m.Disk.Free = m.Disk.Total + 1 },
		"more processor free":     func(m *Machine) { m.CPU.Free = m.CPU.Total + 1 },
		"no memory":               func(m *Machine) { m.Memory = Amount{} },
		"a graphics card unnamed": func(m *Machine) { m.GPUs[0].Name = "" },
		"two cards of one name":   func(m *Machine) { m.GPUs = append(m.GPUs, m.GPUs[0]) },
		"more card memory free":   func(m *Machine) { m.GPUs[0].Memory.Free = m.GPUs[0].Memory.Total + 1 },
		"too many cards": func(m *Machine) {
			m.GPUs = make([]GPU, maxGPUs+1)
			for i := range m.GPUs {
				m.GPUs[i] = GPU{Name: "gpu" + strings.Repeat("x", i), Memory: Amount{Total: 1}}
			}
		},
		"a step of no lease": func(m *Machine) { m.Steps = []StepUse{{MemoryBytes: 1}} },
		"a step twice":       func(m *Machine) { m.Steps = []StepUse{{LeaseID: "lse_1"}, {LeaseID: "lse_1"}} },
		"too many steps": func(m *Machine) {
			for i := range MaxSteps + 1 {
				m.Steps = append(m.Steps, StepUse{LeaseID: "lse_" + strconv.Itoa(i)})
			}
		},
	}
	for name, edit := range machines {
		m := builder()
		edit(&m)
		if _, err := MachineReported(acme, "node:builder-1", m, t0); !errors.Is(err, ErrInvalid) {
			t.Errorf("machine with %s: error = %v, want ErrInvalid", name, err)
		}
	}
	accounts := map[string]func(*Account){
		"no name":            func(a *Account) { a.Name = "" },
		"no provider":        func(a *Account) { a.Provider = "" },
		"quotas though gone": func(a *Account) { a.Gone = true },
		"too many quotas": func(a *Account) {
			for i := range maxQuotas {
				a.Quotas = append(a.Quotas, Quota{Name: "q" + strconv.Itoa(i), Limit: 1, ResetsAt: t0})
			}
		},
		"a quota unnamed":       func(a *Account) { a.Quotas[0].Name = "" },
		"two quotas of a name":  func(a *Account) { a.Quotas[1].Name = a.Quotas[0].Name },
		"a quota with no limit": func(a *Account) { a.Quotas[0].Limit = 0 },
		"a quota with no reset": func(a *Account) { a.Quotas[0].ResetsAt = time.Time{} },
		"a long quota name":     func(a *Account) { a.Quotas[0].Name = strings.Repeat("q", maxName+1) },
	}
	for name, edit := range accounts {
		a := account()
		edit(&a)
		if _, err := AccountReported(acme, "broker", a, t0); !errors.Is(err, ErrInvalid) {
			t.Errorf("account with %s: error = %v, want ErrInvalid", name, err)
		}
	}
	// Used past the limit is a true report: the account is over its quota.
	a := account()
	a.Quotas[0].Used = a.Quotas[0].Limit + 1
	if _, err := AccountReported(acme, "broker", a, t0); err != nil {
		t.Errorf("an account over its quota: %v, want it taken", err)
	}
	// 32 models with four quotas each.
	a = Account{Name: "a", Provider: "anthropic"}
	for i := range 4 * 32 {
		a.Quotas = append(a.Quotas, Quota{Name: "q" + strconv.Itoa(i), Limit: 1, ResetsAt: t0})
	}
	if _, err := AccountReported(acme, "broker", a, t0); err != nil {
		t.Errorf("an account with %d quotas: %v, want it taken", len(a.Quotas), err)
	}
}
