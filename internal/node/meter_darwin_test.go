package node

import "testing"

// A Mac's room is measured from the system itself.
func TestMeasureAMac(t *testing.T) {
	m, err := NewMeter(t.TempDir(), nil).Measure(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if m.Memory.Total < 1<<30 || m.Memory.Free == 0 || m.Memory.Free > m.Memory.Total ||
		m.Disk.Total == 0 || m.Disk.Free > m.Disk.Total || m.CPU.Total < 1000 || m.CPU.Free > m.CPU.Total {
		t.Errorf("measured %+v", m)
	}
}
