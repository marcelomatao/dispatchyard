package cli

import (
	"bytes"
	"path/filepath"
	"testing"
)

func TestNodeUsageErrors(t *testing.T) {
	for name, args := range map[string][]string{
		"no broker":          {"node"},
		"http":               {"node", "--broker", "http://127.0.0.1:1"},
		"a user":             {"node", "--broker", "https://ana@127.0.0.1:1"},
		"too often":          {"node", "--broker", "https://127.0.0.1:1", "--every", "1ms"},
		"a floor of nothing": {"node", "--broker", "https://127.0.0.1:1", "--min-cap", "0"},
		"a floor too low":    {"node", "--broker", "https://127.0.0.1:1", "--min-cap", "4096"},
		"no CA file":         {"node", "--broker", "https://127.0.0.1:1", "--broker-ca", filepath.Join(t.TempDir(), "none")},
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
