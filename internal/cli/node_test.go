package cli

import (
	"bytes"
	"os/user"
	"path/filepath"
	"testing"
)

func TestNodeUsageErrors(t *testing.T) {
	for name, args := range map[string][]string{
		"no broker":               {"node"},
		"http":                    {"node", "--broker", "http://127.0.0.1:1"},
		"a user":                  {"node", "--broker", "https://ana@127.0.0.1:1"},
		"too often":               {"node", "--broker", "https://127.0.0.1:1", "--every", "1ms"},
		"pods and no namespace":   {"node", "--broker", "https://127.0.0.1:1", "--kubernetes-pods", "/sys/fs/cgroup/kubepods.slice"},
		"a namespace and no pods": {"node", "--broker", "https://127.0.0.1:1", "--steps-namespace", "steps"},
		"a path for a namespace":  {"node", "--broker", "https://127.0.0.1:1", "--kubernetes-pods", "/x", "--steps-namespace", "steps/../x"},
		"a floor of nothing":      {"node", "--broker", "https://127.0.0.1:1", "--min-cap", "0"},
		"a floor too low":         {"node", "--broker", "https://127.0.0.1:1", "--min-cap", "4096"},
		"no such group":           {"node", "--broker", "https://127.0.0.1:1", "--socket-group", "no-such-group-dy"},
		"no CA file":              {"node", "--broker", "https://127.0.0.1:1", "--broker-ca", filepath.Join(t.TempDir(), "none")},
	} {
		var stdout, stderr bytes.Buffer
		if exit := Run(t.Context(), args, "dev", &stdout, &stderr); exit != 2 {
			t.Errorf("%s: exit %d, want 2:\n%s", name, exit, stderr.String())
		}
	}
	var stdout, stderr bytes.Buffer
	if exit := Run(t.Context(), []string{"node", "--broker", "https://127.0.0.1:1", "--dir", t.TempDir()},
		"dev", &stdout, &stderr); exit != 1 {
		t.Errorf("a folder with no identity: exit %d, want 1", exit)
	}
}

func TestLookupGroup(t *testing.T) {
	if id, err := lookupGroup("1234"); err != nil || id != 1234 {
		t.Errorf("lookupGroup(1234) = %d, %v", id, err)
	}
	// Group 0 is root on Linux and wheel on macOS.
	zero, err := user.LookupGroupId("0")
	if err != nil {
		t.Fatal(err)
	}
	if id, err := lookupGroup(zero.Name); err != nil || id != 0 {
		t.Errorf("lookupGroup(%s) = %d, %v; want 0", zero.Name, id, err)
	}
	if _, err := lookupGroup("no-such-group-dy"); err == nil {
		t.Error("an unknown group was found")
	}
}
