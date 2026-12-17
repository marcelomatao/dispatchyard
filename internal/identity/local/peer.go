package local

import (
	"fmt"
	"net"
	"strconv"
)

// Peer is the operating system identity of the process at the other end of
// a connection, as the kernel reported it when the connection was accepted.
// It is the RemoteAddr of every connection a Listener accepts, so whoever
// serves the connection can find it there, gRPC handlers through their
// peer's Addr included.
type Peer struct {
	// UID is the peer's effective user id.
	UID uint32
	// PID is the peer's process id, or 0 when the system does not say.
	PID int
}

var _ net.Addr = Peer{}

// Network returns "unix".
func (Peer) Network() string { return "unix" }

// String returns the peer as "uid=<uid> pid=<pid>".
func (p Peer) String() string {
	return "uid=" + strconv.FormatUint(uint64(p.UID), 10) + " pid=" + strconv.Itoa(p.PID)
}

// PeerOf returns the peer an accepted connection's RemoteAddr carries, and
// false for an address that carries none.
func PeerOf(addr net.Addr) (Peer, bool) {
	p, ok := addr.(Peer)
	return p, ok
}

// conn is an accepted connection whose RemoteAddr is its Peer.
type conn struct {
	*net.UnixConn

	peer Peer
}

// RemoteAddr returns the connection's Peer.
func (c *conn) RemoteAddr() net.Addr { return c.peer }

// peerOf asks the kernel who is at the other end of c.
func peerOf(c *net.UnixConn) (Peer, error) {
	raw, err := c.SyscallConn()
	if err != nil {
		return Peer{}, fmt.Errorf("peer credentials: %w", err)
	}
	var (
		p    Peer
		pErr error
	)
	if err := raw.Control(func(fd uintptr) { p, pErr = readPeer(fd) }); err != nil {
		return Peer{}, fmt.Errorf("peer credentials: %w", err)
	}
	if pErr != nil {
		return Peer{}, fmt.Errorf("peer credentials: %w", pErr)
	}
	return p, nil
}
