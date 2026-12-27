package resource

import (
	"errors"
	"fmt"
)

// The limits a report must keep.
const (
	maxName = 63
	maxGPUs = 16
	// maxQuotas is enough for an account of 32 models with four quotas each.
	maxQuotas = 128
	// MaxSteps is how many steps' memory one report may hold.
	MaxSteps = 256
)

// ErrInvalid marks a report that cannot be true, or breaks a limit.
var ErrInvalid = errors.New("resource: invalid report")

func (m Machine) check() error {
	if err := checkName("machine", m.Name); err != nil {
		return err
	}
	if m.Memory.Total == 0 {
		return fmt.Errorf("%w: machine %s reports no memory", ErrInvalid, m.Name)
	}
	for what, a := range map[string]Amount{"memory": m.Memory, "disk": m.Disk, "processor": m.CPU} {
		if a.Free > a.Total {
			return fmt.Errorf("%w: machine %s has more %s free than in all", ErrInvalid, m.Name, what)
		}
	}
	if len(m.GPUs) > maxGPUs {
		return fmt.Errorf("%w: machine %s reports %d graphics cards, at most %d", ErrInvalid, m.Name, len(m.GPUs), maxGPUs)
	}
	seen := make(map[string]bool, len(m.GPUs))
	for _, g := range m.GPUs {
		if err := checkName("graphics card", g.Name); err != nil {
			return err
		}
		if seen[g.Name] {
			return fmt.Errorf("%w: machine %s reports graphics card %s twice", ErrInvalid, m.Name, g.Name)
		}
		seen[g.Name] = true
		if g.Memory.Free > g.Memory.Total {
			return fmt.Errorf("%w: graphics card %s has more memory free than in all", ErrInvalid, g.Name)
		}
	}
	return m.checkSteps()
}

func (m Machine) checkSteps() error {
	if len(m.Steps) > MaxSteps {
		return fmt.Errorf("%w: machine %s reports %d steps, at most %d", ErrInvalid, m.Name, len(m.Steps), MaxSteps)
	}
	seen := make(map[string]bool, len(m.Steps))
	for _, s := range m.Steps {
		if err := checkName("lease", s.LeaseID); err != nil {
			return err
		}
		if seen[s.LeaseID] {
			return fmt.Errorf("%w: machine %s reports the step of lease %s twice", ErrInvalid, m.Name, s.LeaseID)
		}
		seen[s.LeaseID] = true
	}
	return nil
}

func (a Account) check() error {
	if err := checkName("account", a.Name); err != nil {
		return err
	}
	if err := checkName("provider", a.Provider); err != nil {
		return err
	}
	if len(a.Quotas) > maxQuotas {
		return fmt.Errorf("%w: account %s reports %d quotas, at most %d", ErrInvalid, a.Name, len(a.Quotas), maxQuotas)
	}
	if a.Gone && len(a.Quotas) > 0 {
		return fmt.Errorf("%w: account %s is gone and has quotas", ErrInvalid, a.Name)
	}
	seen := make(map[string]bool, len(a.Quotas))
	for _, q := range a.Quotas {
		if q.Name == "" || len(q.Name) > maxName || !printable(q.Name) {
			return fmt.Errorf("%w: account %s has a quota name that is empty, long or not printable", ErrInvalid, a.Name)
		}
		if seen[q.Name] {
			return fmt.Errorf("%w: account %s reports quota %q twice", ErrInvalid, a.Name, q.Name)
		}
		seen[q.Name] = true
		if q.Limit == 0 || q.ResetsAt.IsZero() {
			return fmt.Errorf("%w: quota %q of account %s needs a limit and a reset time", ErrInvalid, q.Name, a.Name)
		}
	}
	return nil
}

// checkName checks the name of a machine, card, account or provider: 1 to
// maxName letters, digits, '.', '_' or '-'.
func checkName(what, s string) error {
	if s == "" || len(s) > maxName {
		return fmt.Errorf("%w: a %s name of %d bytes, want 1 to %d", ErrInvalid, what, len(s), maxName)
	}
	for _, c := range s {
		if !nameChar(c) {
			return fmt.Errorf("%w: a %s name may hold letters, digits, '.', '_' and '-' only", ErrInvalid, what)
		}
	}
	return nil
}

func nameChar(c rune) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '.' || c == '_' || c == '-'
}

func printable(s string) bool {
	for _, c := range s {
		if c < 0x20 || c == 0x7f {
			return false
		}
	}
	return true
}
