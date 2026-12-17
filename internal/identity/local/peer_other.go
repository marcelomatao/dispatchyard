//go:build !linux && !darwin

package local

import "errors"

// errNoPeerCredentials is readPeer's error on a system it cannot ask.
var errNoPeerCredentials = errors.New("not supported on this system")

// readPeer cannot ask this system who a peer is, so every connection is
// refused.
func readPeer(uintptr) (Peer, error) {
	return Peer{}, errNoPeerCredentials
}
