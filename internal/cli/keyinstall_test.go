package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// secretVolume lays out dir the way Kubernetes mounts a Secret: the files
// in a hidden timestamped folder, a ..data link to it, and a link per file.
func secretVolume(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	stamp := filepath.Join(dir, "..2026_12_20_17_00_00.0001")
	if err := os.Mkdir(stamp, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(stamp, name), []byte(body), 0o444); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join("..data", name), filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(filepath.Base(stamp), filepath.Join(dir, "..data")); err != nil {
		t.Fatal(err)
	}
	return dir
}

func runKeysInstallCmd(t *testing.T, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	var out, errOut bytes.Buffer
	code = Run(t.Context(), append([]string{"keys", "install"}, args...), "dev", &out, &errOut)
	return code, out.String(), errOut.String()
}

// keys install copies each file of a Secret volume, and only those, into
// a folder, readable by the copying user only, as the broker requires.
func TestKeysInstallCopiesASecretVolumeOwnerOnly(t *testing.T) {
	from := secretVolume(t, map[string]string{"master.key": "test bytes one", "cp1.key": "test bytes two"})
	to := t.TempDir()
	code, stdout, stderr := runKeysInstallCmd(t, "--from", from, "--to", to)
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, stderr)
	}
	entries, err := os.ReadDir(to)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 {
		t.Fatalf("copied %v, want master.key and cp1.key only", entries)
	}
	for name, want := range map[string]string{"master.key": "test bytes one", "cp1.key": "test bytes two"} {
		path := filepath.Join(to, name)
		info, err := os.Lstat(path)
		if err != nil {
			t.Fatal(err)
		}
		if !info.Mode().IsRegular() || info.Mode().Perm() != 0o400 {
			t.Errorf("%s: mode %v, want a regular file with mode 0400", name, info.Mode())
		}
		got, err := os.ReadFile(path)
		if err != nil || string(got) != want {
			t.Errorf("%s holds %q (%v), want %q", name, got, err, want)
		}
		if !strings.Contains(stdout, name) {
			t.Errorf("the output does not name %s:\n%s", name, stdout)
		}
	}
	if strings.Contains(stdout, "test bytes") || strings.Contains(stderr, "test bytes") {
		t.Errorf("keys install printed a key's contents:\n%s%s", stdout, stderr)
	}
}

// keys install never replaces a file, so a second copy cannot swap a key
// under a running broker.
func TestKeysInstallRefusesToReplaceAFile(t *testing.T) {
	from := secretVolume(t, map[string]string{"master.key": "new bytes"})
	to := t.TempDir()
	if err := os.WriteFile(filepath.Join(to, "master.key"), []byte("old bytes"), 0o400); err != nil {
		t.Fatal(err)
	}
	if code, _, stderr := runKeysInstallCmd(t, "--from", from, "--to", to); code != 1 || !strings.Contains(stderr, "master.key") {
		t.Fatalf("exit %d, want 1 naming master.key:\n%s", code, stderr)
	}
	if got, _ := os.ReadFile(filepath.Join(to, "master.key")); string(got) != "old bytes" {
		t.Errorf("master.key now holds %q, want it unchanged", got)
	}
}

// What keys install refuses to copy: anything but a small regular file
// inside the folder it was given.
func TestKeysInstallRefuses(t *testing.T) {
	outside := filepath.Join(t.TempDir(), "elsewhere")
	if err := os.WriteFile(outside, []byte("not ours"), 0o444); err != nil {
		t.Fatal(err)
	}
	tests := map[string]func(t *testing.T, from string){
		"a link out of the folder": func(t *testing.T, from string) {
			if err := os.Symlink(outside, filepath.Join(from, "stolen.key")); err != nil {
				t.Fatal(err)
			}
		},
		"a folder": func(t *testing.T, from string) {
			if err := os.Mkdir(filepath.Join(from, "sub"), 0o755); err != nil {
				t.Fatal(err)
			}
		},
		"a file over 64 KiB": func(t *testing.T, from string) {
			if err := os.WriteFile(filepath.Join(from, "big.key"), make([]byte, 64<<10+1), 0o444); err != nil {
				t.Fatal(err)
			}
		},
	}
	for name, add := range tests {
		t.Run(name, func(t *testing.T) {
			from := secretVolume(t, map[string]string{"master.key": "test bytes"})
			add(t, from)
			to := t.TempDir()
			if code, _, stderr := runKeysInstallCmd(t, "--from", from, "--to", to); code != 1 {
				t.Fatalf("exit %d, want 1:\n%s", code, stderr)
			}
		})
	}
}

// keys install needs both folders, and a source with at least one file.
func TestKeysInstallNeedsItsFolders(t *testing.T) {
	empty := t.TempDir()
	for name, tc := range map[string]struct {
		args []string
		code int
	}{
		"no flags":         {nil, 2},
		"no --to":          {[]string{"--from", empty}, 2},
		"no --from":        {[]string{"--to", empty}, 2},
		"an extra word":    {[]string{"--from", empty, "--to", t.TempDir(), "more"}, 2},
		"no files":         {[]string{"--from", empty, "--to", t.TempDir()}, 1},
		"a missing --to":   {[]string{"--from", secretVolume(t, map[string]string{"a.key": "x"}), "--to", filepath.Join(empty, "none")}, 1},
		"a missing --from": {[]string{"--from", filepath.Join(empty, "none"), "--to", t.TempDir()}, 1},
	} {
		t.Run(name, func(t *testing.T) {
			if code, _, stderr := runKeysInstallCmd(t, tc.args...); code != tc.code {
				t.Errorf("exit %d, want %d:\n%s", code, tc.code, stderr)
			}
		})
	}
}
