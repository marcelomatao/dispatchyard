//go:build darwin

package local

import "golang.org/x/sys/unix"

// readPeer reads the peer's credentials of the Unix socket fd with
// LOCAL_PEERCRED, and its process id with LOCAL_PEERPID.
func readPeer(fd uintptr) (Peer, error) {
	cred, err := unix.GetsockoptXucred(int(fd), unix.SOL_LOCAL, unix.LOCAL_PEERCRED)
	if err != nil {
		return Peer{}, err
	}
	pid, err := unix.GetsockoptInt(int(fd), unix.SOL_LOCAL, unix.LOCAL_PEERPID)
	if err != nil {
		return Peer{}, err
	}
	return Peer{UID: cred.Uid, PID: pid}, nil
}
