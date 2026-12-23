package node

import (
	"os"
	"path/filepath"
	"testing"
)

// The meter reads this machine as the kernel sees it: some memory, a disk
// and the processor's cores, and, from a stand-in proc folder, exactly
// what the files say.
func TestMeasure(t *testing.T) {
	m := NewMeter(t.TempDir(), nil)
	m.GPUTool = ""
	got, err := m.Measure(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if got.Memory.Total == 0 || got.Memory.Free > got.Memory.Total || got.Disk.Total == 0 ||
		got.Disk.Free > got.Disk.Total || got.CPU.Total == 0 || got.CPU.Free > got.CPU.Total {
		t.Errorf("Measure = %+v", got)
	}

	proc := t.TempDir()
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(proc, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("meminfo", "MemTotal: 1000 kB\nMemAvailable: 250 kB\n")
	write("stat", "cpu 0 0 0 100 0 0 0 0\n")
	m.ProcDir = proc
	if _, err := m.Measure(t.Context()); err != nil {
		t.Fatal(err)
	}
	write("stat", "cpu 100 0 0 100 0 0 0 0\n")
	got, err = m.Measure(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if got.Memory.Total != 1000*1024 || got.Memory.Free != 250*1024 || got.CPU.Free != 0 {
		t.Errorf("from the stand-in files: %+v", got)
	}
	write("meminfo", "nothing\n")
	if _, err := m.Measure(t.Context()); err == nil {
		t.Error("a meminfo with no memory measured")
	}
}

// A graphics tool that fails gives no cards, and the rest is measured.
func TestMeasureWithAFailingGPUTool(t *testing.T) {
	m := NewMeter(t.TempDir(), nil)
	m.GPUTool = "/bin/false"
	got, err := m.Measure(t.Context())
	if err != nil || got.GPUs != nil || got.Memory.Total == 0 {
		t.Errorf("Measure = %+v, %v", got, err)
	}
}
