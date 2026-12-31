package node

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

// ErrNoCgroups is the error of a machine whose cgroups the node agent
// cannot cap steps in: no cgroup v2 folder it may write, or one without
// the memory controller.
var ErrNoCgroups = errors.New("node: no cgroup v2 folder with the memory controller to cap steps in")

// pollEvery is how often the agent looks whether a capped step ended.
const pollEvery = 200 * time.Millisecond

// cgroups caps steps in the cgroup v2 folder root, which the node agent
// owns: one cgroup per lease, its memory.high the lease's cap, so a step
// that tries to use more is held at the cap and slowed, never killed.
type cgroups struct {
	root string
	// made stands in, in tests, for the kernel, which fills a new cgroup
	// with its files.
	made func(dir string)
}

// openCgroups checks root is a cgroup v2 folder with the memory
// controller and lets its children use it.
func openCgroups(root string) (*cgroups, error) {
	b, err := os.ReadFile(filepath.Join(root, "cgroup.controllers")) //nolint:gosec // the operator's cgroup folder
	if err != nil || !slices.Contains(strings.Fields(string(b)), "memory") {
		return nil, fmt.Errorf("%w: %s", ErrNoCgroups, root)
	}
	b, err = os.ReadFile(filepath.Join(root, "cgroup.subtree_control")) //nolint:gosec // the operator's cgroup folder
	if err != nil {
		return nil, fmt.Errorf("%w: %s: %w", ErrNoCgroups, root, err)
	}
	if !slices.Contains(strings.Fields(string(b)), "memory") {
		if err := write(filepath.Join(root, "cgroup.subtree_control"), "+memory"); err != nil {
			return nil, fmt.Errorf("%w: %s: %w", ErrNoCgroups, root, err)
		}
	}
	return &cgroups{root: root}, nil
}

// leaseName is the cgroup of a lease: its id, which the broker makes of
// letters, digits and an underscore, checked so it names one folder.
func leaseName(id string) (string, error) {
	if id == "" || len(id) > 100 {
		return "", fmt.Errorf("node: lease id %q is not one", id)
	}
	for _, c := range id {
		if (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && (c < '0' || c > '9') && c != '_' {
			return "", fmt.Errorf("node: lease id %q is not one", id)
		}
	}
	return "dy-" + id, nil
}

// capProcess puts process pid in a new cgroup for lease id, held at
// memoryHigh bytes, and returns the cgroup's folder.
func (g *cgroups) capProcess(id string, memoryHigh uint64, pid int) (string, error) {
	name, err := leaseName(id)
	if err != nil {
		return "", err
	}
	dir := filepath.Join(g.root, name)
	if err := os.Mkdir(dir, 0o755); err != nil { //nolint:gosec // cgroup folders are read by all
		return "", fmt.Errorf("node: make the cgroup of lease %s: %w", id, err)
	}
	if g.made != nil {
		g.made(dir)
	}
	err = write(filepath.Join(dir, "memory.high"), strconv.FormatUint(memoryHigh, 10))
	if err == nil {
		err = write(filepath.Join(dir, "cgroup.procs"), strconv.Itoa(pid))
	}
	if err != nil {
		return "", errors.Join(fmt.Errorf("node: cap lease %s: %w", id, err), os.Remove(dir))
	}
	return dir, nil
}

// capped returns the leases' cgroups under the root, by lease id: those a
// stopped agent made, whose caps still hold.
func (g *cgroups) capped() map[string]string {
	out := map[string]string{}
	dirs, err := filepath.Glob(filepath.Join(g.root, "dy-*"))
	if err != nil {
		return out
	}
	for _, dir := range dirs {
		id := strings.TrimPrefix(filepath.Base(dir), "dy-")
		if info, err := os.Stat(dir); err == nil && info.IsDir() {
			if _, err := leaseName(id); err == nil {
				out[id] = dir
			}
		}
	}
	return out
}

// waitEmpty returns once no process is left in the cgroup dir, or ctx is
// done. It calls look each time before it looks.
func waitEmpty(ctx context.Context, dir string, look func()) error {
	t := time.NewTicker(pollEvery)
	defer t.Stop()
	for {
		look()
		b, err := os.ReadFile(filepath.Join(dir, "cgroup.events")) //nolint:gosec // the agent's own cgroup
		if err != nil {
			return err
		}
		if bytes.Contains(b, []byte("populated 0")) {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.C:
		}
	}
}

// stepPeak follows the most memory that the step in the cgroup dir uses.
type stepPeak struct {
	dir string
	// whole is whether the step was followed since it started.
	whole bool
	// use is the most seen that memoryUse gave in looks readings, and
	// kernel the most the kernel counted, file caches included.
	use, kernel uint64
	looks       int
}

// minLooks is how many readings it takes to know what a step used: the most
// of fewer may be far below what it reached in between.
const minLooks = 5

// look measures the step once more. Its error is that of the kernel's count.
func (s *stepPeak) look() error {
	if n, err := memoryUse(s.dir); err == nil {
		s.use = max(s.use, n)
		s.looks++
	}
	return s.count()
}

// count reads the most the kernel counted. The kernel keeps it once the
// step has ended, so a last reading then misses nothing.
func (s *stepPeak) count() error {
	n, err := peak(s.dir)
	s.kernel = max(s.kernel, n)
	return err
}

// most is the step's peak: the most seen without the caches that can be
// taken back, or, for a step that was not followed from its start, or for
// too short a time, the kernel's count, which is never too low.
func (s *stepPeak) most() Peak {
	if s.whole && s.use > 0 && s.looks >= minLooks {
		return Peak{MemoryBytes: s.use, WithoutCaches: true}
	}
	return Peak{MemoryBytes: s.kernel}
}

// peak returns the most memory the cgroup dir's processes used, in bytes,
// file caches included.
func peak(dir string) (uint64, error) {
	b, err := os.ReadFile(filepath.Join(dir, "memory.peak")) //nolint:gosec // the agent's own cgroup
	if err != nil {
		return 0, fmt.Errorf("node: read the step's peak (memory.peak needs Linux 5.19): %w", err)
	}
	return strconv.ParseUint(strings.TrimSpace(string(b)), 10, 64)
}

// memoryUse returns the memory the cgroup dir's processes use now, in
// bytes, without the file pages and the kernel's caches that can be taken
// back: the machine's available memory counts those as free already.
func memoryUse(dir string) (uint64, error) {
	b, err := os.ReadFile(filepath.Join(dir, "memory.current")) //nolint:gosec // the agent's own cgroup
	if err != nil {
		return 0, fmt.Errorf("node: read the step's memory: %w", err)
	}
	use, err := strconv.ParseUint(strings.TrimSpace(string(b)), 10, 64)
	if err != nil {
		return 0, fmt.Errorf("%w: memory.current", errFormat)
	}
	b, err = os.ReadFile(filepath.Join(dir, "memory.stat")) //nolint:gosec // the agent's own cgroup
	if err != nil {
		return 0, fmt.Errorf("node: read the step's memory: %w", err)
	}
	seen := 0
	for line := range strings.Lines(string(b)) {
		name, v, _ := strings.Cut(strings.TrimSpace(line), " ")
		switch name {
		case "active_file", "inactive_file", "slab_reclaimable":
			n, err := strconv.ParseUint(v, 10, 64)
			if err != nil {
				return 0, fmt.Errorf("%w: memory.stat %s", errFormat, name)
			}
			use -= min(use, n)
			seen++
		}
	}
	if seen != 3 {
		// Not knowing the caches, the use would look too large.
		return 0, fmt.Errorf("%w: memory.stat has no file pages or no caches", errFormat)
	}
	return use, nil
}

func write(path, v string) error {
	return os.WriteFile(path, []byte(v), 0o644) //nolint:gosec // cgroup files
}
