package scripts

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// fuzzModule writes a throwaway Go module with the given files and returns
// its directory.
func fuzzModule(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	files["go.mod"] = "module example.com/fz\n\ngo 1.24\n"
	for path, content := range files {
		full := filepath.Join(dir, path)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// runFuzz runs fuzz.sh in dir and returns its output and whether it passed.
func runFuzz(t *testing.T, dir, fuzztime string) (string, bool) {
	t.Helper()
	script, err := filepath.Abs("fuzz.sh")
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), script, fuzztime)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOFLAGS=", "GOWORK=off", "GOTOOLCHAIN=local")
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		t.Fatalf("run fuzz.sh: %v\n%s", err, out)
	}
	return string(out), err == nil
}

const passingTarget = `package b

import "testing"

func FuzzPass(f *testing.F) {
	f.Add(1)
	f.Fuzz(func(t *testing.T, n int) {})
}
`

// failingTarget fails on any input but its seed, so the fuzzer finds a
// failing input at once and writes it under testdata/fuzz.
const failingTarget = `package a_test

import "testing"

func FuzzFail(f *testing.F) {
	f.Add(0)
	f.Fuzz(func(t *testing.T, n int) {
		if n != 0 {
			t.Fatalf("n = %d", n)
		}
	})
}
`

func TestFuzzRunsEveryTargetAndReportsFailures(t *testing.T) {
	dir := fuzzModule(t, map[string]string{
		"a/a.go": "package a\n",
		// An external test package, so targets there are found too. It
		// fails first, so the passing target after it shows the run goes on.
		"a/a_test.go": failingTarget,
		"b/b.go":      "package b\n",
		"b/b_test.go": passingTarget,
		"c/c.go":      "package c\n",
		"c/c_test.go": "package c\n\nimport \"testing\"\n\nfunc TestPlain(t *testing.T) {}\n",
	})

	out, ok := runFuzz(t, dir, "2000x")
	// go list reports package folders with symlinks resolved; on macOS the
	// temp folder /var/... is really /private/var/....
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}

	if ok {
		t.Errorf("fuzz.sh passed with a failing target:\n%s", out)
	}
	for _, want := range []string{
		"── fuzz: example.com/fz/a FuzzFail for 2000x ──",
		"failing input " + filepath.Join(resolved, "a", "testdata", "fuzz", "FuzzFail"),
		"── fuzz: example.com/fz/b FuzzPass for 2000x ──",
		"── fuzz: 2 targets for 2000x each, 1 failed ──",
		"FAILED: example.com/fz/a FuzzFail",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
}

// A package whose only test file is behind the integration tag is still
// found: the store packages keep their fuzz targets in files like that.
func TestFuzzRunsIntegrationTargets(t *testing.T) {
	dir := fuzzModule(t, map[string]string{
		"a/a.go":      "package a\n",
		"a/a_test.go": "//go:build integration\n\n" + failingTarget,
		"b/b.go":      "package b\n",
		"b/b_test.go": passingTarget,
	})

	out, ok := runFuzz(t, dir, "2000x")

	if ok {
		t.Errorf("fuzz.sh passed with a failing integration target:\n%s", out)
	}
	for _, want := range []string{
		"── fuzz: 2 targets for 2000x each, 1 failed ──",
		"FAILED: example.com/fz/a FuzzFail",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
}

func TestFuzzPassesWhenEveryTargetPasses(t *testing.T) {
	dir := fuzzModule(t, map[string]string{
		"b/b.go":      "package b\n",
		"b/b_test.go": passingTarget,
	})

	out, ok := runFuzz(t, dir, "10x")

	if !ok {
		t.Errorf("fuzz.sh failed with only passing targets:\n%s", out)
	}
	if !strings.Contains(out, "── fuzz: 1 targets for 10x each, 0 failed ──") {
		t.Errorf("output lacks the summary:\n%s", out)
	}
}
