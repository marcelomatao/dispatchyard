// Command dispatchyard-cedar is the policy plugin for Cedar. The broker's
// plugin host starts it, with the path of its socket in
// DISPATCHYARD_PLUGIN_SOCKET and nothing else. This file holds only wiring.
package main

import (
	"github.com/marcelomatao/dispatchyard/internal/plugins/cedar"
	"github.com/marcelomatao/dispatchyard/sdk/go/plugin"
)

func main() {
	plugin.Main(cedar.Plugin())
}
