package lease

import "testing"

func TestDefaultPolicyIsUsable(t *testing.T) {
	if err := DefaultPolicy().Check(); err != nil {
		t.Fatal(err)
	}
	bad := map[string]func(*Policy){
		"no floor for tests": func(p *Policy) { delete(p.Floors, "test") },
		"leave above enter":  func(p *Policy) { p.LeaveTight, p.EnterTight = 0.9, 0.8 },
		"leave at enter":     func(p *Policy) { p.LeaveTight = p.EnterTight },
		"enter past full":    func(p *Policy) { p.EnterTight = 1.1 },
		"no lease per agent": func(p *Policy) { p.PerAgent = 0 },
		"fewer per customer": func(p *Policy) { p.PerCustomer = p.PerAgent - 1 },
		"no memory for builds": func(p *Policy) {
			p.Floors["build"] = Amounts{DiskBytes: p.Floors["build"].DiskBytes}
		},
		"an estimate of nothing":    func(p *Policy) { p.EstimateTimes = 0 },
		"reports stale at once":     func(p *Policy) { p.StaleAfter = 0 },
		"no queue per agent":        func(p *Policy) { p.QueuedPerAgent = 0 },
		"fewer queued per customer": func(p *Policy) { p.QueuedPerCustomer = p.QueuedPerAgent - 1 },
	}
	for name, edit := range bad {
		p := DefaultPolicy()
		edit(&p)
		if p.Check() == nil {
			t.Errorf("a policy with %s passed its check", name)
		}
	}
}

// A step gets its kind's floor, or its own estimate where that is larger.
func TestSize(t *testing.T) {
	p := DefaultPolicy()
	if got := p.size("test", Amounts{}); got != (Room{MemoryBytes: p.Floors["test"].MemoryBytes, DiskBytes: p.Floors["test"].DiskBytes}) {
		t.Errorf("a test with no estimate gets %+v, want the floor", got)
	}
	got := p.size("test", Amounts{MemoryBytes: 12 * gib, DiskBytes: gib, Tokens: 5})
	if got.MemoryBytes != 12*gib || got.DiskBytes != 5*gib {
		t.Errorf("a test estimated at 12 GiB of memory and 1 of disk gets %+v", got)
	}
}

// A machine becomes tight at the entering line and eases only at the lower
// leaving line: a machine whose use hovers around either line does not
// flap.
func TestBandsDoNotFlap(t *testing.T) {
	p := DefaultPolicy()
	const total = 100
	tight := false
	var changes int
	// Memory use goes up past the entering line, then hovers around it,
	// then around the leaving line, then goes down.
	for _, used := range []uint64{50, 85, 89, 90, 89, 91, 88, 90, 85, 81, 80, 81, 79, 82, 70} {
		next := p.tight(tight, used, total, 10, total)
		if next != tight {
			changes++
		}
		tight = next
	}
	if changes != 2 || tight {
		t.Errorf("the machine changed band %d times and ends tight = %v; want 2 changes, ending eased", changes, tight)
	}
	if !p.tight(false, 10, total, 95, total) {
		t.Error("a machine with its disk past the entering line is not tight")
	}
	if !p.tight(true, 10, total, 81, total) {
		t.Error("a tight machine with its disk above the leaving line eased")
	}
	if p.tight(false, 0, 0, 0, 0) {
		t.Error("a machine that reports nothing is tight")
	}
}

func TestKinds(t *testing.T) {
	k := Kinds()
	if len(k) != 4 || k[0] != "build" || k[3] != "model_call" {
		t.Errorf("Kinds() = %v", k)
	}
	k[0] = "changed"
	if Kinds()[0] != "build" {
		t.Error("changing what Kinds returned changed the kinds")
	}
}
