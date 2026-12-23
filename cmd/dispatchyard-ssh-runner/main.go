// Command dispatchyard-ssh-runner is the runner plugin for machines
// reached over ssh. The broker's plugin host starts it in a folder only
// it may enter, with the path of its socket in DISPATCHYARD_PLUGIN_SOCKET
// and nothing else. This file holds only wiring.
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/marcelomatao/dispatchyard/internal/plugins"
	"github.com/marcelomatao/dispatchyard/internal/plugins/runner"
	"github.com/marcelomatao/dispatchyard/internal/plugins/sshrunner"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	path := os.Getenv(plugins.EnvSocket)
	if path == "" {
		fmt.Fprintln(os.Stderr, "dispatchyard-ssh-runner: a plugin the broker starts; "+plugins.EnvSocket+" is not set")
		os.Exit(2)
	}
	// The host keys an admin granted go in the plugin's own folder.
	if err := runner.Serve(ctx, path, sshrunner.New("known_hosts")); err != nil {
		fmt.Fprintln(os.Stderr, "dispatchyard-ssh-runner:", err)
		os.Exit(1)
	}
}
