package cli

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestFindHome(t *testing.T) {
	t.Setenv("HOME", "/home/ana")
	t.Setenv(homeEnv, "")
	for _, tc := range []struct{ flag, env, want string }{
		{"", "", "/home/ana/.dispatchyard"}, {"", "/srv/dy", "/srv/dy"}, {"/opt/dy", "/srv/dy", "/opt/dy"}, {"/opt/../dy", "", "/dy"},
	} {
		t.Setenv(homeEnv, tc.env)
		if got, err := findHome(tc.flag); err != nil || string(got) != tc.want {
			t.Errorf("findHome(%q) with %q = %q, %v, want %q", tc.flag, tc.env, got, err, tc.want)
		}
	}
}

// The folder holds the broker's keys, so one that others can reach is
// refused, and so is one whose sockets no system would open.
func TestHomeMake(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "a", "dy")
	if len(home(dir).adminSocket()) > maxSocketPath {
		dir = filepath.Join("/tmp", filepath.Base(t.TempDir())+"-dy-up-test")
		t.Cleanup(func() { _ = os.RemoveAll(dir) })
	}
	h := home(dir)
	if err := h.make(); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(dir); err != nil || info.Mode().Perm() != 0o700 {
		t.Errorf("made %v, %v, want it for its owner alone", info, err)
	}
	if err := h.make(); err != nil {
		t.Errorf("again: %v", err)
	}
	if err := os.Chmod(dir, 0o755); err != nil { //nolint:gosec // the case under test
		t.Fatal(err)
	}
	if err := h.make(); err == nil || !strings.Contains(err.Error(), "chmod 700") {
		t.Errorf("one that others can reach: %v", err)
	}
	if err := home("/tmp/" + strings.Repeat("d", 100)).make(); err == nil || !strings.Contains(err.Error(), "--home") {
		t.Errorf("one too deep: %v", err)
	}
}

func TestMachineName(t *testing.T) {
	for in, want := range map[string]string{
		"studio": "studio", "Ana's MacBook": "ana-s-macbook", "": "this-computer", "...": "this-computer", "büro": "b-ro",
		strings.Repeat("a", 90): strings.Repeat("a", 63),
	} {
		if got := machineName(in); got != want {
			t.Errorf("machineName(%q) = %q, want %q", in, got, want)
		}
	}
}

// What up refuses changes nothing on the disk.
func TestUpRefuses(t *testing.T) {
	dir := t.TempDir()
	h := filepath.Join(dir, "h")
	for name, args := range map[string][]string{
		"a customer that is no id": {"up", "--home", h, "--customer", "Acme Inc"},
		"an unknown flag":          {"up", "--home", h, "--hme"},
	} {
		var stderr bytes.Buffer
		if code := Run(t.Context(), args, "test", io.Discard, &stderr); code != 2 || stderr.Len() == 0 {
			t.Errorf("%s: exit %d, %q", name, code, stderr.String())
		}
		if _, err := os.Stat(h); err == nil {
			t.Errorf("%s: made its folder", name)
		}
	}
}

// Only errors of the broker's log reach the person, in words.
func TestTeeErrors(t *testing.T) {
	var all, people bytes.Buffer
	w := teeErrors{&all, &people}
	for _, line := range []string{`{"level":"INFO","msg":"listening"}`, `{"level":"ERROR","msg":"open the event log","err":"no room"}`} {
		if _, err := io.WriteString(w, line+"\n"); err != nil {
			t.Fatal(err)
		}
	}
	if strings.Count(all.String(), "\n") != 2 || people.String() != "dispatchyard up: open the event log: no room\n" {
		t.Errorf("the log %q, people %q", all.String(), people.String())
	}
}

// A step is held through the user's systemd where one answers, and runs as
// it is, with a word about it, where none does.
func TestHold(t *testing.T) {
	bin := t.TempDir()
	t.Setenv("PATH", bin)
	var said bytes.Buffer
	path, argv := hold(t.Context(), "lse_1", 64<<20, "/bin/echo", []string{"echo", "x"}, &said)
	if path != "/bin/echo" || !slices.Equal(argv, []string{"echo", "x"}) || !strings.Contains(said.String(), "64 MiB, so it runs unheld") {
		t.Errorf("with no systemd: %s %q, %q", path, argv, said.String())
	}
	run := filepath.Join(bin, "systemd-run")
	for script, held := range map[string]bool{"#!/bin/sh\nexit 0\n": true, "#!/bin/sh\nexit 1\n": false} {
		if err := os.WriteFile(run, []byte(script), 0o700); err != nil { //nolint:gosec // a program to run
			t.Fatal(err)
		}
		said.Reset()
		path, argv = hold(t.Context(), "lse_1", 64<<20, "/bin/echo", []string{"echo", "x"}, &said)
		want := []string{run, "--user", "--scope", "--quiet", "--collect", "--property=MemoryHigh=67108864", "--", "/bin/echo", "x"}
		if held != (path == run) || held && !slices.Equal(argv, want) || held != (said.Len() == 0) {
			t.Errorf("held %v: %s %q, %q", held, path, argv, said.String())
		}
	}
}
