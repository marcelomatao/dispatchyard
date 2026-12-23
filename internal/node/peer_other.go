//go:build !linux

package node

import (
	"errors"
	"net"
)

// peerPID is known on Linux only, for now.
func peerPID(net.Conn) (int, error) {
	return 0, errors.New("node: capping steps works on Linux only, for now")
}
