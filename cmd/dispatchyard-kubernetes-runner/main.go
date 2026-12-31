// Command dispatchyard-kubernetes-runner is the runner plugin for
// Kubernetes. The broker's plugin host starts it, in the broker's pod,
// with the path of its socket in DISPATCHYARD_PLUGIN_SOCKET and nothing
// else; it reaches the cluster with the pod's service account. This file
// holds only wiring.
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/marcelomatao/dispatchyard/internal/plugins"
	"github.com/marcelomatao/dispatchyard/internal/plugins/kuberunner"
	"github.com/marcelomatao/dispatchyard/internal/plugins/runner"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	path := os.Getenv(plugins.EnvSocket)
	if path == "" {
		fmt.Fprintln(os.Stderr, "dispatchyard-kubernetes-runner: a plugin the broker starts; "+plugins.EnvSocket+" is not set")
		os.Exit(2)
	}
	r := kuberunner.New()
	err := runner.Serve(ctx, path, r)
	r.Close()
	if err != nil {
		fmt.Fprintln(os.Stderr, "dispatchyard-kubernetes-runner:", err)
		os.Exit(1)
	}
}
