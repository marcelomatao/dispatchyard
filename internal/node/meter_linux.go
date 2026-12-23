package node

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"

	"golang.org/x/sys/unix"

	"github.com/marcelomatao/dispatchyard/internal/resource"
)

// Measure returns the machine's room now: its memory, its disk, the
// processor's room since the last measurement (since boot at the first),
// and its graphics cards. The machine's name is the broker's to give,
// from its certificate.
func (m *Meter) Measure(ctx context.Context) (resource.Machine, error) {
	var out resource.Machine
	f, err := os.Open(filepath.Join(m.ProcDir, "meminfo"))
	if err != nil {
		return out, fmt.Errorf("node: read the memory: %w", err)
	}
	out.Memory, err = parseMeminfo(f)
	_ = f.Close()
	if err != nil {
		return out, err
	}
	var st unix.Statfs_t
	if err := unix.Statfs(m.DiskPath, &st); err != nil {
		return out, fmt.Errorf("node: read the disk at %s: %w", m.DiskPath, err)
	}
	bsize := uint64(st.Bsize) //nolint:gosec // a block size is positive
	out.Disk = resource.Amount{Total: st.Blocks * bsize, Free: st.Bavail * bsize}
	f, err = os.Open(filepath.Join(m.ProcDir, "stat"))
	if err != nil {
		return out, fmt.Errorf("node: read the processor: %w", err)
	}
	cur, err := parseStat(f)
	_ = f.Close()
	if err != nil {
		return out, err
	}
	m.mu.Lock()
	out.CPU = cpuFree(m.last, cur, runtime.NumCPU())
	m.last = cur
	m.mu.Unlock()
	out.GPUs = m.gpus(ctx)
	return out, nil
}
