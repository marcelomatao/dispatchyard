package node

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fakeCgroup is a folder laid out as a cgroup v2 root, whose files are
// plain files.
func fakeCgroup(t *testing.T, controllers string) string {
	t.Helper()
	root := t.TempDir()
	for name, body := range map[string]string{"cgroup.controllers": controllers, "cgroup.subtree_control": ""} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func read(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path) //nolint:gosec // a test's own files
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// A lease's cgroup holds its process at the cap, by memory.high, and its
// peak is read once it is empty.
func TestCgroupsCapAProcess(t *testing.T) {
	root := fakeCgroup(t, "cpu memory pids\n")
	g, err := openCgroups(root)
	if err != nil {
		t.Fatal(err)
	}
	if got := read(t, filepath.Join(root, "cgroup.subtree_control")); got != "+memory" {
		t.Errorf("subtree_control = %q, want +memory", got)
	}
	dir, err := g.capProcess("lse_ABC123", 512<<20, 4242)
	if err != nil {
		t.Fatal(err)
	}
	if dir != filepath.Join(root, "dy-lse_ABC123") || read(t, filepath.Join(dir, "memory.high")) != "536870912" ||
		read(t, filepath.Join(dir, "cgroup.procs")) != "4242" {
		t.Errorf("the cgroup %s", dir)
	}
	if _, err := os.Stat(filepath.Join(dir, "memory.max")); err == nil {
		t.Error("the cgroup sets memory.max, which kills a step that goes over")
	}
	events := filepath.Join(dir, "cgroup.events")
	if err := os.WriteFile(events, []byte("populated 1\nfrozen 0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	go func() {
		time.Sleep(3 * pollEvery)
		_ = os.WriteFile(events, []byte("populated 0\nfrozen 0\n"), 0o600)
	}()
	if err := waitEmpty(t.Context(), dir); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "memory.peak"), []byte("123456\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if p, err := peak(dir); err != nil || p != 123456 {
		t.Errorf("peak = %d, %v", p, err)
	}
	if _, err := g.capProcess("lse_ABC123", 1, 1); err == nil {
		t.Error("a second cgroup for the same lease")
	}
	for _, bad := range []string{"", "../escape", "a/b", strings.Repeat("a", 101)} {
		if _, err := g.capProcess(bad, 1, 1); err == nil {
			t.Errorf("lease id %q made a cgroup", bad)
		}
	}
}

func TestOpenCgroupsNeedsTheMemoryController(t *testing.T) {
	if _, err := openCgroups(fakeCgroup(t, "cpu pids\n")); !errors.Is(err, ErrNoCgroups) {
		t.Errorf("no memory controller: %v, want ErrNoCgroups", err)
	}
	if _, err := openCgroups(t.TempDir()); !errors.Is(err, ErrNoCgroups) {
		t.Errorf("not a cgroup: %v, want ErrNoCgroups", err)
	}
}

// A step's memory use is what its cgroup holds without the file pages and
// kernel caches that can be taken back, which the machine's available
// memory counts as free. Without those numbers there is no use to tell.
func TestMemoryUseLeavesOutWhatCanBeTakenBack(t *testing.T) {
	const stat = "anon 500\nfile 330\nshmem 30\nactive_file 100\ninactive_file 200\nslab_reclaimable 50\nslab 70\n"
	tests := []struct {
		name, current, stat string
		want                uint64
		fails               bool
	}{
		{name: "caches left out", current: "1000\n", stat: stat, want: 650},
		{name: "caches read later, and larger", current: "300\n", stat: stat, want: 0},
		{name: "no numbers of the caches", current: "1000\n", stat: "anon 500\n", fails: true},
		{name: "a stat that is not a number", current: "1000\n", stat: strings.Replace(stat, "200", "x", 1), fails: true},
		{name: "a use that is not a number", current: "max\n", stat: stat, fails: true},
		{name: "no cgroup", fails: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			for name, v := range map[string]string{"memory.current": tt.current, "memory.stat": tt.stat} {
				if v == "" {
					continue
				}
				if err := os.WriteFile(filepath.Join(dir, name), []byte(v), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			got, err := memoryUse(dir)
			if (err != nil) != tt.fails || got != tt.want {
				t.Errorf("memoryUse = %d, %v; want %d, an error: %v", got, err, tt.want, tt.fails)
			}
		})
	}
}
