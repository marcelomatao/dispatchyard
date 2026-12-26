// Package node is the node agent: a small daemon on each machine that
// measures the machine's memory, disk, processor and graphics cards and
// reports them to the brokers over mutual TLS, with the certificate the
// machine joined with. It runs nothing and stops nothing on anyone's
// behalf.
package node

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/marcelomatao/dispatchyard/internal/resource"
)

// errFormat is a source the agent reads that is not as the kernel or the
// tool writes it.
var errFormat = errors.New("node: unexpected format")

// parseMeminfo reads /proc/meminfo's total and available memory, in bytes.
func parseMeminfo(r io.Reader) (resource.Amount, error) {
	var a resource.Amount
	var seen int
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) != 3 || f[2] != "kB" {
			continue
		}
		v, err := strconv.ParseUint(f[1], 10, 64)
		if err != nil || v > 1<<53 {
			return a, fmt.Errorf("%w: meminfo %s", errFormat, f[0])
		}
		switch f[0] {
		case "MemTotal:":
			a.Total, seen = v*1024, seen|1
		case "MemAvailable:":
			a.Free, seen = v*1024, seen|2
		}
	}
	if err := sc.Err(); err != nil {
		return a, err
	}
	if seen != 3 || a.Free > a.Total {
		return a, fmt.Errorf("%w: meminfo has no MemTotal and MemAvailable", errFormat)
	}
	return a, nil
}

// cpuTimes is the processor's time since boot, in the kernel's ticks: all
// of it, and the idle part.
type cpuTimes struct{ total, idle uint64 }

// parseStat reads /proc/stat's first line, the time of all processors.
func parseStat(r io.Reader) (cpuTimes, error) {
	line, err := bufio.NewReader(r).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return cpuTimes{}, err
	}
	f := strings.Fields(line)
	if len(f) < 5 || f[0] != "cpu" {
		return cpuTimes{}, fmt.Errorf("%w: stat has no cpu line", errFormat)
	}
	var t cpuTimes
	// user nice system idle iowait irq softirq steal; guest time is in
	// user's already.
	for i, s := range f[1:min(len(f), 9)] {
		v, err := strconv.ParseUint(s, 10, 64)
		if err != nil {
			return cpuTimes{}, fmt.Errorf("%w: stat field %d", errFormat, i+1)
		}
		t.total += v
		if i == 3 || i == 4 { // idle and iowait
			t.idle += v
		}
	}
	return t, nil
}

// cpuFree is the processor room between two readings of /proc/stat, in
// thousandths of a core, of cores in all.
func cpuFree(prev, cur cpuTimes, cores int) resource.Amount {
	total := uint64(cores) * 1000 //nolint:gosec // runtime.NumCPU is positive
	a := resource.Amount{Total: total, Free: total}
	if cur.total <= prev.total || cur.idle < prev.idle {
		return a
	}
	idle := min(cur.idle-prev.idle, cur.total-prev.total)
	a.Free = total * idle / (cur.total - prev.total)
	return a
}

// GPUQuery is the fixed command line the agent reads NVIDIA cards with.
var GPUQuery = []string{"--query-gpu=index,name,memory.total,memory.free", "--format=csv,noheader,nounits"}

// parseNvidiaSMI reads nvidia-smi's answer to GPUQuery: a line per card,
// its memory in MiB.
func parseNvidiaSMI(out string) ([]resource.GPU, error) {
	var gpus []resource.GPU
	for line := range strings.SplitSeq(strings.TrimSpace(out), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		f := strings.Split(line, ",")
		if len(f) != 4 {
			return nil, fmt.Errorf("%w: nvidia-smi line %q", errFormat, line)
		}
		total, err1 := strconv.ParseUint(strings.TrimSpace(f[2]), 10, 64)
		free, err2 := strconv.ParseUint(strings.TrimSpace(f[3]), 10, 64)
		if err1 != nil || err2 != nil || free > total || total > 1<<30 {
			return nil, fmt.Errorf("%w: nvidia-smi memory on %q", errFormat, line)
		}
		gpus = append(gpus, resource.GPU{
			Name:   "gpu" + strings.TrimSpace(f[0]) + " " + strings.TrimSpace(f[1]),
			Memory: resource.Amount{Total: total << 20, Free: free << 20},
		})
	}
	return gpus, nil
}

// memoryAtLevel is a Mac's memory of total bytes, of which macOS says that
// level percent could be had: what is free and what it gives up when asked.
func memoryAtLevel(total uint64, level uint32) resource.Amount {
	return resource.Amount{Total: total, Free: total / 100 * uint64(min(level, 100))}
}

// parseLoadAvg reads macOS's vm.loadavg, three fixed-point averages of the
// steps running at once and the scale they are in: the processor's room, in
// thousandths of a core of cores, is what the last minute's leave.
func parseLoadAvg(raw []byte, cores int) (resource.Amount, error) {
	// struct loadavg { fixpt_t ldavg[3]; long fscale; }, whose long is
	// aligned to 8 bytes.
	if len(raw) < 24 {
		return resource.Amount{}, errors.New("node: vm.loadavg is too short")
	}
	load, scale := uint64(binary.LittleEndian.Uint32(raw)), binary.LittleEndian.Uint64(raw[16:])
	if scale == 0 {
		return resource.Amount{}, errors.New("node: vm.loadavg has no scale")
	}
	total := uint64(cores) * 1000 //nolint:gosec // runtime.NumCPU is positive
	return resource.Amount{Total: total, Free: total - min(total, load*1000/scale)}, nil
}
