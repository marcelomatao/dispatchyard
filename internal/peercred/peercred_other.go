//go:build !linux

package peercred

import (
	"errors"
	"net"
)

// PID is known on Linux only, for now.
func PID(net.Conn) (int, error) {
	return 0, errors.New("peercred: known on Linux only, for now")
}
