package cli

import (
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"syscall"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/config"
	"github.com/marcelomatao/dispatchyard/internal/plugins"
	"github.com/marcelomatao/dispatchyard/internal/plugins/sandbox"
)

// placePlugins returns where settings s put the broker's plugins, with the
// command that sandboxes each: this program's plugins sandbox, unless
// plugins_sandbox is none. With plugins to start itself, it refuses a kernel that
// cannot sandbox them, rather than run them unconfined.
func placePlugins(s config.Settings) (pluginPlace, error) {
	at := pluginPlace{file: s.PluginsFile, dir: s.PluginsDir}
	if s.PluginsFile == "" || s.PluginsSandbox == config.SandboxNone {
		return at, nil
	}
	a, err := plugins.LoadApprovals(s.PluginsFile)
	if err != nil {
		return at, err
	}
	if !a.Local() {
		return at, nil // each runs elsewhere, and is sandboxed there
	}
	if sandbox.ABI() < 1 {
		return at, fmt.Errorf("plugins_sandbox is %s, but this system cannot sandbox a plugin: run the broker on "+
			"Linux 5.13 or later with Landlock on, or set plugins_sandbox to %s to run plugins unconfined",
			config.SandboxLandlock, config.SandboxNone)
	}
	exe, err := os.Executable()
	if err != nil {
		return at, fmt.Errorf("find this program, which sandboxes the plugins: %w", err)
	}
	at.sandbox = []string{exe, "plugins", "sandbox"}
	return at, nil
}

// runPluginsSandbox runs plugins sandbox, which the broker runs for each
// plugin: it keeps itself to the rules its flags give, then becomes the
// plugin's program, which stays kept to them.
func runPluginsSandbox(args []string, stderr io.Writer) int {
	r, argv, err := sandbox.Parse(args)
	if err != nil {
		printf(stderr, "dispatchyard plugins sandbox: %v\n", err)
		return 2
	}
	// The sandbox is the thread's, which then becomes the program.
	runtime.LockOSThread()
	if err := sandbox.Restrict(r); err != nil {
		printf(stderr, "dispatchyard plugins sandbox: %v\n", err)
		return 1
	}
	for try := 0; ; try++ {
		err = syscall.Exec(argv[0], argv, os.Environ()) //nolint:gosec // the program the broker checked and copied
		// A fork elsewhere in the broker may briefly hold the new program
		// open for writing.
		if !errors.Is(err, syscall.ETXTBSY) || try == 9 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	printf(stderr, "dispatchyard plugins sandbox: %v\n", err)
	return 126
}
