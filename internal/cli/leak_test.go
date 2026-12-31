package cli

import (
	"os"
	"testing"

	"go.uber.org/goleak"
)

// TestMain fails the package's tests if any goroutine they started is still
// running when they end. The broker sandboxes a plugin by running its own
// program as plugins sandbox; in these tests that program is this one.
func TestMain(m *testing.M) {
	if len(os.Args) > 2 && os.Args[1] == "plugins" && os.Args[2] == "sandbox" {
		os.Exit(runPluginsSandbox(os.Args[3:], os.Stderr))
	}
	if len(os.Args) == 3 && os.Args[1] == "judgment" && os.Args[2] == "agent" {
		os.Exit(runJudgmentAgent(os.Stdin, os.Stdout, os.Stderr))
	}
	goleak.VerifyTestMain(m)
}
