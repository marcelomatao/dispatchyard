// Command dispatchyard-a2a is the agent protocol plugin for A2A agents. The
// broker's plugin host starts it, with the path of its socket in
// DISPATCHYARD_PLUGIN_SOCKET and nothing else. This file holds only wiring.
package main

import (
	"github.com/marcelomatao/dispatchyard/internal/plugins/a2a"
	"github.com/marcelomatao/dispatchyard/sdk/go/plugin"
)

func main() {
	plugin.Main(a2a.Plugin())
}
