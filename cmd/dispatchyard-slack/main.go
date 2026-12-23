// Command dispatchyard-slack is the notifier plugin for Slack. The
// broker's plugin host starts it, with the path of its socket in
// DISPATCHYARD_PLUGIN_SOCKET and nothing else. This file holds only wiring.
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/marcelomatao/dispatchyard/internal/plugins"
	"github.com/marcelomatao/dispatchyard/internal/plugins/slack"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	path := os.Getenv(plugins.EnvSocket)
	if path == "" {
		fmt.Fprintln(os.Stderr, "dispatchyard-slack: a plugin the broker starts; "+plugins.EnvSocket+" is not set")
		os.Exit(2)
	}
	if err := slack.Serve(ctx, path, slack.New()); err != nil {
		fmt.Fprintln(os.Stderr, "dispatchyard-slack:", err)
		os.Exit(1)
	}
}
