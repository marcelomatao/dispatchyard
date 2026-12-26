package runner

import (
	"fmt"
	"strconv"
	"strings"

	"google.golang.org/protobuf/proto"

	runnerv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/plugin/runner/v1"
)

// The floor of a runner that is granted no other: what a node agent holds
// a step at at least, and a tenth of a core.
const (
	DefaultMinMemory    = 64 << 20
	DefaultMinCPUMillis = 100
)

// The least floor a runner takes: less would let a step barely run.
const (
	leastMinMemory    = 1 << 20
	leastMinCPUMillis = 10
)

// Floor is the least a runner holds a step at, whatever caps the broker
// asks for. The runner's admin sets it, not the broker.
type Floor struct {
	MemoryBytes, CPUMillis uint64
}

// ParseFloor reads the min_caps grant: memory_bytes=N and cpu_millis=N,
// separated by spaces or lines, either one left out at its default.
func ParseFloor(grant string) (Floor, error) {
	f := Floor{MemoryBytes: DefaultMinMemory, CPUMillis: DefaultMinCPUMillis}
	seen := map[string]bool{}
	for _, word := range strings.Fields(grant) {
		name, text, _ := strings.Cut(word, "=")
		n, err := strconv.ParseUint(text, 10, 63)
		switch {
		case err != nil || seen[name]:
			return Floor{}, fmt.Errorf("runner: min_caps: %q is not one memory_bytes=N or cpu_millis=N", word)
		case name == "memory_bytes" && n >= leastMinMemory:
			f.MemoryBytes = n
		case name == "cpu_millis" && n >= leastMinCPUMillis:
			f.CPUMillis = n
		default:
			return Floor{}, fmt.Errorf("runner: min_caps: %q: give memory_bytes, at least %d, or cpu_millis, at least %d",
				word, leastMinMemory, leastMinCPUMillis)
		}
		seen[name] = true
	}
	return f, nil
}

// Raise returns r with each of its caps that is below the floor raised to
// it. A cap of zero, which is no cap, stays.
func (f Floor) Raise(r *runnerv1.RunRequest) *runnerv1.RunRequest {
	raise := func(v, least uint64) uint64 {
		if v == 0 {
			return 0
		}
		return max(v, least)
	}
	out := proto.CloneOf(r)
	if c := out.GetCaps(); c != nil {
		c.MemoryHighBytes = raise(c.GetMemoryHighBytes(), f.MemoryBytes)
		c.CpuMillis = raise(c.GetCpuMillis(), f.CPUMillis)
	}
	return out
}
