package runner

import (
	"testing"

	runnerv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/plugin/runner/v1"
)

func TestParseFloor(t *testing.T) {
	for grant, want := range map[string]Floor{
		"":               {64 << 20, 100},
		"cpu_millis=250": {64 << 20, 250},
		"memory_bytes=1073741824\ncpu_millis=500\n": {1 << 30, 500},
	} {
		if got, err := ParseFloor(grant); err != nil || got != want {
			t.Errorf("ParseFloor(%q) = %v, %v; want %v", grant, got, err, want)
		}
	}
	for _, grant := range []string{"64", "memory_bytes", "memory_bytes=0", "memory_bytes=-1", "cpu_millis=1", "disk=5",
		"cpu_millis=100 cpu_millis=200", "memory_bytes=99999999999999999999"} {
		if got, err := ParseFloor(grant); err == nil {
			t.Errorf("ParseFloor(%q) = %v, want an error", grant, got)
		}
	}
}

func TestRaise(t *testing.T) {
	f := Floor{MemoryBytes: 1000, CPUMillis: 100}
	for _, c := range []struct{ mem, cpu, wantMem, wantCPU uint64 }{
		{1, 1, 1000, 100}, {0, 0, 0, 0}, {1000, 100, 1000, 100}, {5000, 1, 5000, 100},
	} {
		in := &runnerv1.RunRequest{LeaseId: "l", Caps: &runnerv1.Caps{MemoryHighBytes: c.mem, CpuMillis: c.cpu}}
		got := f.Raise(in)
		if g := got.GetCaps(); g.GetMemoryHighBytes() != c.wantMem || g.GetCpuMillis() != c.wantCPU || got.GetLeaseId() != "l" {
			t.Errorf("Raise(%v) = %v", c, g)
		}
		if in.GetCaps().GetMemoryHighBytes() != c.mem {
			t.Error("Raise changed the request it was given")
		}
	}
	if got := f.Raise(&runnerv1.RunRequest{}); got.GetCaps() != nil {
		t.Errorf("no caps became %v", got.GetCaps())
	}
}
