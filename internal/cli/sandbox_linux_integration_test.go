//go:build integration && linux

package cli

import (
	"os"

	"github.com/marcelomatao/dispatchyard/internal/plugins/sandbox"
)

// testSandbox is the command that sandboxes a plugin in these tests, as
// the broker's own program does, or nil where the kernel cannot. TestMain
// answers it.
func testSandbox() []string {
	if sandbox.ABI() < 1 {
		return nil
	}
	return []string{os.Args[0], "plugins", "sandbox"}
}
