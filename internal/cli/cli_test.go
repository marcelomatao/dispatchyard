package cli

import (
	"bytes"
	"strings"
	"testing"
)

func TestRunVersion(t *testing.T) {
	tests := []struct {
		args []string
		want string
	}{
		{args: []string{"--version"}, want: "dispatchyard v1.2.3\n"},
		{args: []string{"-version"}, want: "dispatchyard v1.2.3\n"},
		{args: []string{"version"}, want: "dispatchyard v1.2.3\n"},
		{args: []string{"server", "--version"}, want: "dispatchyard server v1.2.3\n"},
		{args: []string{"node", "--version"}, want: "dispatchyard node v1.2.3\n"},
		{args: []string{"ctl", "--version"}, want: "dispatchyard ctl v1.2.3\n"},
	}
	for _, tt := range tests {
		t.Run(strings.Join(tt.args, " "), func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := Run(t.Context(), tt.args, "v1.2.3", &stdout, &stderr)
			if code != 0 {
				t.Fatalf("exit %d, stderr %q", code, stderr.String())
			}
			if stdout.String() != tt.want {
				t.Errorf("stdout %q, want %q", stdout.String(), tt.want)
			}
		})
	}
}

func TestRunUsageErrors(t *testing.T) {
	tests := []struct {
		name string
		args []string
	}{
		{name: "no command", args: nil},
		{name: "unknown command", args: []string{"launch"}},
		{name: "unknown flag", args: []string{"server", "--bogus"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			if code := Run(t.Context(), tt.args, "dev", &stdout, &stderr); code != 2 {
				t.Errorf("exit %d, want 2", code)
			}
			if !strings.Contains(stderr.String(), "usage: dispatchyard") {
				t.Errorf("stderr %q, want the usage help", stderr.String())
			}
			if stdout.Len() != 0 {
				t.Errorf("stdout %q, want nothing", stdout.String())
			}
		})
	}
}

func TestRunHelp(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := Run(t.Context(), []string{"help"}, "dev", &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d", code)
	}
	for _, cmd := range []string{"server", "node", "ctl", "version"} {
		if !strings.Contains(stdout.String(), cmd) {
			t.Errorf("help does not mention %q:\n%s", cmd, stdout.String())
		}
	}
}

// A command that is not built yet says so and fails, rather than pretending to run.
func TestRunCommandNotBuiltYet(t *testing.T) {
	for _, cmd := range []string{"node"} {
		t.Run(cmd, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			if code := Run(t.Context(), []string{cmd}, "dev", &stdout, &stderr); code != 1 {
				t.Errorf("exit %d, want 1", code)
			}
			if !strings.Contains(stderr.String(), "not built yet") {
				t.Errorf("stderr %q, want a not built yet message", stderr.String())
			}
		})
	}
}

// The server refuses to listen anywhere but loopback until sign-in and TLS
// are built, and says so as a usage error before opening anything.
func TestRunServerRefusesPublicAddress(t *testing.T) {
	tests := [][]string{
		{"server", "--grpc-addr", "0.0.0.0:7070"},
		{"server", "--http-addr", ":7080"},
		{"server", "--http-addr", "192.0.2.1:7080"},
	}
	for _, args := range tests {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			if code := Run(t.Context(), args, "dev", &stdout, &stderr); code != 2 {
				t.Errorf("exit %d, want 2", code)
			}
			if !strings.Contains(stderr.String(), "loopback") {
				t.Errorf("stderr %q, want it to name loopback", stderr.String())
			}
		})
	}
}

func TestRunServerHelpListsAddresses(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := Run(t.Context(), []string{"server", "--help"}, "dev", &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d", code)
	}
	for _, flag := range []string{"-grpc-addr", "-http-addr"} {
		if !strings.Contains(stderr.String(), flag) {
			t.Errorf("server help does not list %s:\n%s", flag, stderr.String())
		}
	}
}

// The metrics page is on loopback only too.
func TestRunServerRefusesPublicMetricsAddress(t *testing.T) {
	for _, addr := range []string{"0.0.0.0:7090", ":7090"} {
		t.Run(addr, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			args := []string{"server", "--metrics-addr", addr}
			if code := Run(t.Context(), args, "dev", &stdout, &stderr); code != 2 {
				t.Errorf("exit %d, want 2", code)
			}
			if !strings.Contains(stderr.String(), "loopback") {
				t.Errorf("stderr %q, want it to name loopback", stderr.String())
			}
		})
	}
}

func TestRunServerHelpListsMetricsAddress(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := Run(t.Context(), []string{"server", "--help"}, "dev", &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d", code)
	}
	if !strings.Contains(stderr.String(), "-metrics-addr") {
		t.Errorf("server help does not list -metrics-addr:\n%s", stderr.String())
	}
}
