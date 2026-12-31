package node

import (
	"context"
	"fmt"
	"runtime"

	"golang.org/x/sys/unix"

	"github.com/marcelomatao/dispatchyard/internal/resource"
)

// Measure returns this Mac's room now: its memory, by the share that macOS
// says programs could still have, its disk, and the processor's room by the
// load of the last minute.
func (m *Meter) Measure(context.Context) (resource.Machine, error) {
	_ = m.state
	var out resource.Machine
	total, err := unix.SysctlUint64("hw.memsize")
	if err != nil {
		return out, fmt.Errorf("node: read the memory: %w", err)
	}
	level, err := unix.SysctlUint32("kern.memorystatus_level")
	if err != nil {
		return out, fmt.Errorf("node: read the memory: %w", err)
	}
	out.Memory = memoryAtLevel(total, level)
	var st unix.Statfs_t
	if err := unix.Statfs(m.DiskPath, &st); err != nil {
		return out, fmt.Errorf("node: read the disk at %s: %w", m.DiskPath, err)
	}
	bsize := uint64(st.Bsize)
	out.Disk = resource.Amount{Total: st.Blocks * bsize, Free: st.Bavail * bsize}
	raw, err := unix.SysctlRaw("vm.loadavg")
	if err != nil {
		return out, fmt.Errorf("node: read the processor: %w", err)
	}
	out.CPU, err = parseLoadAvg(raw, runtime.NumCPU())
	return out, err
}

// meterState is what the meter keeps between measurements: nothing here.
type meterState struct{}
