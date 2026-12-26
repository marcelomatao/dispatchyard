//go:build !linux || !(amd64 || arm64)

package agent

import "errors"

// Supported says whether this system has the cage.
const Supported = false

// Enter fails: only Linux on amd64 and arm64 has the cage, and the agent
// does not run without it.
func Enter() error {
	return errors.New("agent: the judgment agent runs only on Linux, on amd64 or arm64")
}
