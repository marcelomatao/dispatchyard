package scripts

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// checksumsOf writes a checksums.txt of a release's archives of version for
// the platforms, each with a sha256 of its own, and returns its path.
func checksumsOf(t *testing.T, version string, platforms ...string) string {
	t.Helper()
	var b strings.Builder
	for i, p := range platforms {
		fmt.Fprintf(&b, "%s  dispatchyard_%s_%s.tar.gz\n", strings.Repeat(fmt.Sprint(i+1), 64), version, p)
		fmt.Fprintf(&b, "%s  dispatchyard-plugins_%s_%s.tar.gz\n", strings.Repeat("f", 64), version, p)
	}
	path := filepath.Join(t.TempDir(), "checksums.txt")
	if err := os.WriteFile(path, []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// The formula names each platform's own archive with its own checksum.
func TestHomebrewFormula(t *testing.T) {
	all := []string{"darwin_arm64", "darwin_amd64", "linux_arm64", "linux_amd64"}
	run := func(args ...string) (string, error) {
		out, err := exec.CommandContext(t.Context(), "./homebrew-formula.sh", args...).CombinedOutput()
		return string(out), err
	}
	out, err := run("1.2.3", checksumsOf(t, "1.2.3", all...))
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	for i, p := range all {
		want := fmt.Sprintf("url \"https://github.com/marcelomatao/dispatchyard/releases/download/v1.2.3/dispatchyard_1.2.3_%s.tar.gz\"\n      sha256 %q",
			p, strings.Repeat(fmt.Sprint(i+1), 64))
		if strings.Count(out, want) != 1 {
			t.Errorf("%s: the formula lacks %q", p, want)
		}
	}
	if strings.Contains(out, strings.Repeat("f", 64)) {
		t.Error("the formula takes the plugins' archive")
	}
	for name, args := range map[string][]string{
		"an archive missing": {"1.2.3", checksumsOf(t, "1.2.3", all[:3]...)},
		"another version":    {"1.2.4", checksumsOf(t, "1.2.3", all...)},
		"a tag":              {"v1.2.3", checksumsOf(t, "1.2.3", all...)},
		"no version":         {`1"; evil`, checksumsOf(t, "1.2.3", all...)},
		"no checksums":       {"1.2.3"},
	} {
		if out, err := run(args...); err == nil || strings.Contains(out, "class Dispatchyard") {
			t.Errorf("%s: %v, %s", name, err, out)
		}
	}
}

// The packages bring the service that the guide names, and it runs the one
// command of the guide from where they install it. A broker that crashed is
// started again, and one that exits with 2, for a bad setting, is not.
func TestPackagesBringTheUsersService(t *testing.T) {
	service, err := os.ReadFile("../deploy/local/dispatchyard.service")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(service), "ExecStart=/usr/bin/dispatchyard up\n") {
		t.Errorf("the service does not run dispatchyard up:\n%s", service)
	}
	for _, want := range []string{"\nRestart=on-failure\n", "\nRestartPreventExitStatus=2\n", "\nEnvironment=GOTRACEBACK=crash\n", "\nLimitCORE=0\n"} {
		if !strings.Contains(string(service), want) {
			t.Errorf("the service lacks %q", strings.TrimSpace(want))
		}
	}
	config, err := os.ReadFile("../.goreleaser.yaml")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"formats: [deb, rpm, archlinux]", "bindir: /usr/bin",
		"src: deploy/local/dispatchyard.service\n        dst: /usr/lib/systemd/user/dispatchyard.service\n"} {
		if !strings.Contains(string(config), want) {
			t.Errorf(".goreleaser.yaml lacks %q", want)
		}
	}
}
