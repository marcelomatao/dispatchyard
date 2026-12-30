// Command dispatchyard-rego is the policy plugin for Rego, the language of
// Open Policy Agent. The broker's plugin host starts it, with the path of its
// socket in DISPATCHYARD_PLUGIN_SOCKET and nothing else. This file holds only
// wiring.
package main

import "github.com/marcelomatao/dispatchyard/cmd/dispatchyard-rego/rego"

func main() {
	rego.Main()
}
