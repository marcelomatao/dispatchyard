package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/marcelomatao/dispatchyard/internal/replay"
	"github.com/marcelomatao/dispatchyard/internal/replay/replaytest"
	"github.com/marcelomatao/dispatchyard/internal/store/sqlite"
)

// log replay prints the fixed and the learned values side by side for each
// loop, from the lease policy it is given, and leaves the log as it was.
func TestLogReplay(t *testing.T) {
	dir := t.TempDir()
	path, policy := filepath.Join(dir, "log.db"), filepath.Join(t.TempDir(), "policy.json")
	running := filepath.Join(t.TempDir(), "log.db")
	s, err := sqlite.Open(t.Context(), running)
	if err != nil {
		t.Fatal(err)
	}
	replaytest.Record(t, s, "acme", 60)
	before, err := s.Head(t.Context(), "acme")
	if err != nil {
		t.Fatal(err)
	}
	// The log as a broker that was killed leaves it, with its -wal file.
	files := func(at string) (out [2]string) {
		t.Helper()
		for i, name := range []string{at, at + "-wal"} {
			b, err := os.ReadFile(name) //nolint:gosec // the test's own file
			if err != nil {
				t.Fatal(err)
			}
			out[i] = string(b)
		}
		return out
	}
	log := files(running)
	for i, name := range []string{path, path + "-wal"} {
		if err := os.WriteFile(name, []byte(log[i]), 0o600); err != nil {
			t.Fatal(err)
		}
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
		"code-review\n    fixed    ", "claude, tokens: 1 resets with ", "10 calls could wait", "shop, test: 60 changes, ", "over 58 steps"} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in:\n%s", want, out)
		}
	}
	if files(path) != log {
		t.Error("the log's files changed")
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 2 {
		t.Errorf("beside the log there are %v, %v; want its -wal file alone", entries, err)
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

// A side of which no call succeeded says so in place of a cost, and one with
// no run whose time counts in place of a time.
func TestReplayPrintsNoCostWithoutASuccess(t *testing.T) {
	var out strings.Builder
	printReplay(&out, replay.Report{Places: []replay.Places{{Kind: "test",
		Fixed: replay.PlacesSide{Runs: 40, Failed: 1}, Learned: replay.PlacesSide{Runs: 50, Timed: 40, Slowness: 0.5}}}, Models: []replay.Models{{Class: "review",
		Fixed: replay.ModelsSide{Calls: 40}, Learned: replay.ModelsSide{Calls: 50, Succeeded: 0.5, CostEach: 2}}}})
	for _, want := range []string{"fixed    40 runs, no time known, 100% failed\n", "learned  50 runs, 0.50 times as long, 0% failed\n",
		"fixed    40 calls, no successes\n", "learned  50 calls, 50% succeeded, a cost of 2.00 for each success\n"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("no %q in:\n%s", want, &out)
		}
	}
	if strings.Contains(out.String(), "a cost of 0.00") {
		t.Errorf("a cost of nothing in:\n%s", &out)
	}
}
