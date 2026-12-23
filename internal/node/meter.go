package node

import (
	"log/slog"
	"os/exec"
)

// Meter measures the machine's room. Build one with NewMeter.
type Meter struct {
	// DiskPath is the file system whose room is the machine's disk.
	DiskPath string
	// ProcDir is where the kernel's process files are, /proc by default.
	ProcDir string
	// GPUTool is the nvidia-smi to run with GPUQuery, or "" for none.
	GPUTool string
	logger  *slog.Logger
	state   meterState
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
