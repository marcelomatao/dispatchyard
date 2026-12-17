//go:build linux

package local

import "golang.org/x/sys/unix"

// readPeer reads the peer's credentials of the Unix socket fd with
// SO_PEERCRED.
func readPeer(fd uintptr) (Peer, error) {
	cred, err := unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
	if err != nil {
		return Peer{}, err
	}
	return Peer{UID: cred.Uid, PID: int(cred.Pid)}, nil
}
