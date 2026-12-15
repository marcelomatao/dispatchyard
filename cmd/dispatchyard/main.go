// Command dispatchyard is the one Dispatchyard binary: the broker server, the
// node agent and the command line client. This file holds only wiring.
package main

import (
	"context"
	"os"
	"os/signal"
	"runtime/debug"
	"syscall"

	"github.com/marcelomatao/dispatchyard/internal/cli"
)

// version is set at release time with -ldflags "-X main.version=v1.2.3".
var version = ""

func main() {
	os.Exit(run())
}

// run runs the command line until it is done or the process gets SIGINT or
// SIGTERM, which cancel its context so a server stops cleanly.
func run() int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return cli.Run(ctx, os.Args[1:], buildVersion(), os.Stdout, os.Stderr)
}

// buildVersion is the release version, or the module version Go recorded in
// the binary, or "dev" for a local build.
func buildVersion() string {
	if version != "" {
		return version
	}
	if info, ok := debug.ReadBuildInfo(); ok && info.Main.Version != "" && info.Main.Version != "(devel)" {
		return info.Main.Version
	}
	return "dev"
}
