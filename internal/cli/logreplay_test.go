package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/marcelomatao/dispatchyard/internal/replay/replaytest"
	"github.com/marcelomatao/dispatchyard/internal/store/sqlite"
)

// log replay prints the fixed and the learned values side by side for each
// loop, from the lease policy it is given, and leaves the log as it was.
func TestLogReplay(t *testing.T) {
	dir := t.TempDir()
	path, policy := filepath.Join(dir, "log.db"), filepath.Join(dir, "policy.json")
	s, err := sqlite.Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	replaytest.Record(t, s, "acme", 60)
	before, err := s.Head(t.Context(), "acme")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(policy, []byte(`{"models":{"code-review":{"options":[{"account":"claude","model":"large","succeeded":18,"failed":2,"cost":3},
		{"account":"openai","model":"small","succeeded":8,"failed":2,"cost":1}]}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	code, out, stderr := runCLI(t, "log", "replay", "--sqlite", path, "--customer", "acme", "--lease-policy", policy)
	if code != 0 || stderr != "" {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	for _, want := range []string{"customer \"acme\"", "test, 60 runs\n    fixed    4.0 GiB, 0 needed more\n    learned  ", "fixed    60 runs, ",
		"code-review\n    fixed    ", "claude, tokens: 1 resets with ", "10 calls could wait", "shop, test: 60 changes, ", "over 59 steps"} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in:\n%s", want, out)
		}
	}
	if s, err = sqlite.Open(t.Context(), path); err != nil {
		t.Fatal(err)
	}
	defer s.Close() //nolint:errcheck // a test's reads
	if after, err := s.Head(t.Context(), "acme"); err != nil || after != before {
		t.Errorf("the log changed: %v to %v, %v", before, after, err)
	}
	for name, tc := range map[string]struct {
		args []string
		code int
		says string
	}{
		"no customer":  {[]string{"--sqlite", path}, 2, "name one customer"},
		"no store":     {[]string{"--customer", "acme"}, 2, "name one store"},
		"unknown flag": {[]string{"--nope"}, 2, "usage"},
		"help":         {[]string{"--help"}, 0, "Read the report before"},
		"an empty log": {[]string{"--sqlite", path, "--customer", "other"}, 1, "the log is empty"},
		"no such file": {[]string{"--sqlite", path + "x", "--customer", "acme"}, 1, "open the log"},
		"a bad policy": {[]string{"--sqlite", path, "--customer", "acme", "--lease-policy", path}, 1, "lease_policy_file"},
	} {
		if code, _, stderr := runCLI(t, append([]string{"log", "replay"}, tc.args...)...); code != tc.code || !strings.Contains(stderr, tc.says) {
			t.Errorf("%s: exit %d, %s", name, code, stderr)
		}
	}
}
