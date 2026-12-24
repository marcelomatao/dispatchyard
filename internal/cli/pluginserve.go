package cli

import (
	"context"
	"flag"
	"io"

	"github.com/marcelomatao/dispatchyard/internal/config"
	"github.com/marcelomatao/dispatchyard/internal/observe"
	"github.com/marcelomatao/dispatchyard/internal/plugins"
)

// runPluginsServe runs plugins serve, which starts one plugin away from its
// broker and serves it on a socket until ctx ends.
func runPluginsServe(ctx context.Context, args []string, stderr io.Writer) int {
	var file, name, socket, dir, box string
	_, code, ok := pluginsFlags("serve", args, 0, stderr, func(fs *flag.FlagSet) {
		fs.StringVar(&file, "plugins-file", "", "the plugins `file` that approves the plugin, with its grants")
		fs.StringVar(&name, "name", "", "the plugin's `name` in it")
		fs.StringVar(&socket, "socket", "", "the unix socket to serve it on, an absolute `path`")
		fs.StringVar(&dir, "dir", "", "the `folder` to run it from, which must allow running programs; empty is the system's for temporary files")
		fs.StringVar(&box, "sandbox", config.SandboxLandlock, "landlock, or none to run it unconfined")
	})
	if !ok {
		return code
	}
	if file == "" || name == "" || socket == "" || (box != config.SandboxLandlock && box != config.SandboxNone) {
		printf(stderr, "dispatchyard plugins serve: give --plugins-file, --name and --socket, and --sandbox landlock or none\n")
		return 2
	}
	at, err := placePlugins(config.Settings{PluginsFile: file, PluginsDir: dir, PluginsSandbox: box})
	if err != nil {
		printf(stderr, "dispatchyard plugins serve: %v\n", err)
		return 2
	}
	a, err := plugins.LoadApprovals(file)
	if err != nil {
		printf(stderr, "dispatchyard plugins serve: %v\n", err)
		return 2
	}
	h := plugins.Host{Approvals: a, Dir: at.dir, Logger: observe.NewLogger(stderr, nil), Sandbox: at.sandbox}
	if err := h.Expose(ctx, name, socket); err != nil {
		printf(stderr, "dispatchyard plugins serve: %v\n", err)
		return 1
	}
	return 0
}
