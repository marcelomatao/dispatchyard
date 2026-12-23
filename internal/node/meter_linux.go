package node

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"time"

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
	m.state.mu.Lock()
	out.CPU = cpuFree(m.state.last, cur, runtime.NumCPU())
	m.state.last = cur
	m.state.mu.Unlock()
	out.GPUs = m.gpus(ctx)
	return out, nil
}

// meterState is what the meter keeps between measurements.
type meterState struct {
	mu   sync.Mutex
	last cpuTimes // the processor's time at the last measurement
}

// gpuTimeout bounds one reading of the graphics cards.
const gpuTimeout = 5 * time.Second

// gpus reads the NVIDIA cards, or none when the tool is missing or fails,
// which is logged: a card the agent cannot read is no room it can offer.
// The tool runs with GPUQuery, fixed, and nothing else.
func (m *Meter) gpus(ctx context.Context) []resource.GPU {
	if m.GPUTool == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, gpuTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, m.GPUTool, GPUQuery...).Output() //nolint:gosec // nvidia-smi from the PATH, fixed arguments
	if err == nil {
		var g []resource.GPU
		if g, err = parseNvidiaSMI(string(out)); err == nil {
			return g
		}
	}
	m.logger.WarnContext(ctx, "read the graphics cards", "tool", m.GPUTool, "err", err)
	return nil
}
