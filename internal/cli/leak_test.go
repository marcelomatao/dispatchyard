package cli

import (
	"os"
	"testing"

	"go.uber.org/goleak"

	"github.com/marcelomatao/dispatchyard/internal/plugins/sandbox"
)

// TestMain fails the package's tests if any goroutine they started is still
// running when they end. The broker sandboxes a plugin by running its own
// program as plugins sandbox; in these tests that program is this one.
func TestMain(m *testing.M) {
	if len(os.Args) > 2 && os.Args[1] == "plugins" && os.Args[2] == "sandbox" {
		os.Exit(runPluginsSandbox(os.Args[3:], os.Stderr))
	}
	goleak.VerifyTestMain(m)
}

// testSandbox is the command that sandboxes a plugin in these tests, as
// the broker's own program does, or nil where the kernel cannot.
func testSandbox() []string {
	if sandbox.ABI() < 1 {
		return nil
	}
	return []string{os.Args[0], "plugins", "sandbox"}
}
