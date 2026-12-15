//go:build e2e

package e2e

import (
	"errors"
	"os/exec"
	"strings"
	"testing"
)

// TestE2EVersion starts the binary and each of its three commands and reads
// the version each prints.
func TestE2EVersion(t *testing.T) {
	tests := []struct {
		name string
		args []string
		want string
	}{
		{name: "binary", args: []string{"--version"}, want: "dispatchyard "},
		{name: "version command", args: []string{"version"}, want: "dispatchyard "},
		{name: "server", args: []string{"server", "--version"}, want: "dispatchyard server "},
		{name: "node", args: []string{"node", "--version"}, want: "dispatchyard node "},
		{name: "ctl", args: []string{"ctl", "--version"}, want: "dispatchyard ctl "},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out, err := exec.CommandContext(t.Context(), binary, tt.args...).CombinedOutput()
			if err != nil {
				t.Fatalf("dispatchyard %s: %v\n%s", strings.Join(tt.args, " "), err, out)
			}
			got := string(out)
			if !strings.HasPrefix(got, tt.want) || strings.Count(got, "\n") != 1 {
				t.Errorf("dispatchyard %s printed %q, want one line starting %q",
					strings.Join(tt.args, " "), got, tt.want)
			}
		})
	}
}

// TestE2EUnknownCommand checks that a wrong command fails with usage help
// instead of starting anything.
func TestE2EUnknownCommand(t *testing.T) {
	out, err := exec.CommandContext(t.Context(), binary, "launch").CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 2 {
		t.Fatalf("dispatchyard launch: err %v, want exit status 2\n%s", err, out)
	}
	if !strings.Contains(string(out), "usage: dispatchyard") {
		t.Errorf("dispatchyard launch printed %q, want the usage help", out)
	}
}
