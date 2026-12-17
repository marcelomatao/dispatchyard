// Package local is Dispatchyard's identity in local mode: a Unix socket that
// only the owner's account can open, with the operating system user of every
// peer checked when it connects, and the token an agent started over stdio
// takes from its environment.
package local

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

const (
	// dirMode is the socket directory's mode when Listen makes it.
	dirMode = 0o700
	// socketMode lets only the owner connect to the socket.
	socketMode = 0o600
	// staleDialTimeout bounds the check that nothing answers on an old socket.
	staleDialTimeout = time.Second
)

var (
	// ErrUnsafeDir is returned when the socket's directory is not a
	// directory, can be reached by group or others, or belongs to another
	// user.
	ErrUnsafeDir = errors.New("socket directory is not private to this user")
	// ErrInUse is returned when something already answers on the socket.
	ErrInUse = errors.New("socket is in use")
	// ErrPathTaken is returned when the socket path holds something that is
	// not this user's socket, which Listen leaves alone.
	ErrPathTaken = errors.New("socket path holds something else")
)

// Options configure Listen.
type Options struct {
	// Logger receives a line for every connection refused. Nil discards them.
	Logger *slog.Logger
}

// Listener is a Unix socket listener that only the owner's account can reach.
// It implements net.Listener.
type Listener struct {
	unix *net.UnixListener
	uid  int
	log  *slog.Logger
}

var _ net.Listener = (*Listener)(nil)

// Listen listens on a Unix socket at path that only the process's effective
// user can open. It makes the socket's directory with mode 0700 when it is
// missing, and refuses one that group or others can reach or that belongs to
// another user. The socket gets mode 0600. An old socket at path is replaced
// only when it is this user's and nothing answers on it.
func Listen(ctx context.Context, path string, opts Options) (*Listener, error) {
	return listen(ctx, path, os.Geteuid(), opts)
}

// listen is Listen for the user uid.
func listen(ctx context.Context, path string, uid int, opts Options) (*Listener, error) {
	if path == "" {
		return nil, errors.New("listen: empty socket path")
	}
	path = filepath.Clean(path)
	if err := privateDir(filepath.Dir(path), uid); err != nil {
		return nil, err
	}
	if err := checkSocketPath(ctx, path, uid); err != nil {
		return nil, err
	}
	var lc net.ListenConfig
	lis, err := lc.Listen(ctx, "unix", path)
	if err != nil {
		return nil, fmt.Errorf("listen on %s: %w", path, err)
	}
	unixLis, ok := lis.(*net.UnixListener)
	if !ok {
		return nil, errors.Join(fmt.Errorf("listen on %s: not a unix listener", path), lis.Close())
	}
	// The directory already keeps others out; the socket's own mode is a
	// second wall.
	if err := os.Chmod(path, socketMode); err != nil {
		return nil, errors.Join(fmt.Errorf("set the socket's mode: %w", err), lis.Close())
	}
	log := opts.Logger
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return &Listener{unix: unixLis, uid: uid, log: log}, nil
}

// Accept waits for the next connection from a process of the listener's own
// user and returns it, with the process's Peer as its RemoteAddr. A
// connection from any other user, or whose peer cannot be read, is closed at
// once, before anything is read from it or written to it, logged, and not
// returned.
func (l *Listener) Accept() (net.Conn, error) {
	for {
		c, err := l.unix.AcceptUnix()
		if err != nil {
			return nil, err
		}
		peer, err := peerOf(c)
		switch {
		case err != nil:
			l.log.Warn("refused a connection whose user cannot be read", "err", err)
		case int(peer.UID) != l.uid:
			l.log.Warn("refused a connection from another user", "uid", peer.UID)
		default:
			return &conn{UnixConn: c, peer: peer}, nil
		}
		// The refused peer only learns that the connection closed.
		_ = c.Close()
	}
}

// Close stops listening and removes the socket file.
func (l *Listener) Close() error {
	return l.unix.Close()
}

// Addr returns the socket's address.
func (l *Listener) Addr() net.Addr {
	return l.unix.Addr()
}

// privateDir makes dir with mode 0700 when it is missing, and checks that it
// is a directory, not a link, that only uid owns and can reach.
func privateDir(dir string, uid int) error {
	if err := os.MkdirAll(dir, dirMode); err != nil {
		return fmt.Errorf("make the socket directory: %w", err)
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return fmt.Errorf("check the socket directory: %w", err)
	}
	if !info.IsDir() {
		return fmt.Errorf("%w: %s is not a directory", ErrUnsafeDir, dir)
	}
	if perm := info.Mode().Perm(); perm&0o077 != 0 {
		return fmt.Errorf("%w: %s has mode %04o, want no access for group or others",
			ErrUnsafeDir, dir, uint32(perm))
	}
	if owner, ok := ownerOf(info); !ok || owner != uid {
		return fmt.Errorf("%w: %s belongs to uid %d", ErrUnsafeDir, dir, owner)
	}
	return nil
}

// checkSocketPath returns nil when path is free, after removing an old socket
// of uid's that nothing answers on.
func checkSocketPath(ctx context.Context, path string, uid int) error {
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("check the socket path: %w", err)
	}
	if info.Mode().Type() != fs.ModeSocket {
		return fmt.Errorf("%w: %s is not a socket", ErrPathTaken, path)
	}
	if owner, ok := ownerOf(info); !ok || owner != uid {
		return fmt.Errorf("%w: %s belongs to uid %d", ErrPathTaken, path, owner)
	}
	d := net.Dialer{Timeout: staleDialTimeout}
	c, err := d.DialContext(ctx, "unix", path)
	if err == nil {
		return errors.Join(fmt.Errorf("%w: %s", ErrInUse, path), c.Close())
	}
	if !errors.Is(err, syscall.ECONNREFUSED) {
		return fmt.Errorf("check the old socket %s: %w", path, err)
	}
	if err := os.Remove(path); err != nil {
		return fmt.Errorf("remove the old socket: %w", err)
	}
	return nil
}

// ownerOf returns the uid that owns the file info describes.
func ownerOf(info fs.FileInfo) (int, bool) {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return -1, false
	}
	return int(st.Uid), true
}
