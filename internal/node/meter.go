package node

import (
	"context"
	"log/slog"
	"os/exec"
	"sync"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/resource"
)

// gpuTimeout bounds one reading of the graphics cards.
const gpuTimeout = 5 * time.Second

// Meter measures the machine's room. Build one with NewMeter.
type Meter struct {
	// DiskPath is the file system whose room is the machine's disk.
	DiskPath string
	// ProcDir is where the kernel's process files are, /proc by default.
	ProcDir string
	// GPUTool is the nvidia-smi to run with GPUQuery, or "" for none.
	GPUTool string
	logger  *slog.Logger

	mu   sync.Mutex
	last cpuTimes // the processor's time at the last measurement
}

// NewMeter returns a meter of the file system at diskPath, which reads
// NVIDIA cards through nvidia-smi when it is on the PATH.
func NewMeter(diskPath string, logger *slog.Logger) *Meter {
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	tool, err := exec.LookPath("nvidia-smi")
	if err != nil {
		tool = ""
	}
	return &Meter{DiskPath: diskPath, ProcDir: "/proc", GPUTool: tool, logger: logger}
}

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
