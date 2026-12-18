package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRunServerHelpListsMCPSocket(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := Run(t.Context(), []string{"server", "--help"}, "dev", &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d", code)
	}
	if !strings.Contains(stderr.String(), "-mcp-socket") {
		t.Errorf("server help does not list -mcp-socket:\n%s", stderr.String())
	}
}

// The mcp command's help says what it is for and how it finds the broker.
func TestRunMCPHelp(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := Run(t.Context(), []string{"mcp", "--help"}, "dev", &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d", code)
	}
	for _, want := range []string{"stdin", "-socket", "--mcp-socket"} {
		if !strings.Contains(stderr.String(), want) {
			t.Errorf("mcp help does not mention %s:\n%s", want, stderr.String())
		}
	}
}

func TestRunMCPNeedsASocket(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := Run(t.Context(), []string{"mcp"}, "dev", &stdout, &stderr); code != 2 {
		t.Errorf("exit %d, want 2:\n%s", code, stderr.String())
	}
	if !strings.Contains(stderr.String(), "--socket") {
		t.Errorf("stderr does not name --socket:\n%s", stderr.String())
	}
	if stdout.Len() != 0 {
		t.Errorf("stdout, the MCP channel, holds %q", stdout.String())
	}
}

// With no broker on the socket, the command fails, says so on stderr and
// writes nothing on stdout, which the agent reads as MCP.
func TestRunMCPWithoutABroker(t *testing.T) {
	dir, err := os.MkdirTemp("", "dy")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "mcp.sock")
	var stdout, stderr bytes.Buffer
	if code := Run(t.Context(), []string{"mcp", "--socket", sock}, "dev", &stdout, &stderr); code != 1 {
		t.Errorf("exit %d, want 1:\n%s", code, stderr.String())
	}
	if !strings.Contains(stderr.String(), "no broker answers") {
		t.Errorf("stderr does not say no broker answers:\n%s", stderr.String())
	}
	if stdout.Len() != 0 {
		t.Errorf("stdout, the MCP channel, holds %q", stdout.String())
	}
}
