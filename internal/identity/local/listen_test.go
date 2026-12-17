package local

import (
	"context"
	"errors"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"testing"
)

// shortDir returns a new directory with a short path, removed after the test.
// A socket path is limited to about a hundred bytes (104 on macOS), which a
// test's own t.TempDir can exceed.
func shortDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "dy")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(dir); err != nil {
			t.Error(err)
		}
	})
	return dir
}

// listenT listens on path for the test and closes the listener after it.
func listenT(t *testing.T, path string) *Listener {
	t.Helper()
	l, err := Listen(t.Context(), path, Options{})
	if err != nil {
		t.Fatalf("Listen(%s) = %v", path, err)
	}
	t.Cleanup(func() { _ = l.Close() })
	return l
}

func mode(t *testing.T, path string) fs.FileMode {
	t.Helper()
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	return info.Mode()
}

// Listen makes the socket's directory, private to the owner, and a socket
// only the owner may open.
func TestListenMakesAPrivateDirAndSocket(t *testing.T) {
	sock := filepath.Join(shortDir(t), "run", "dy.sock")
	l := listenT(t, sock)

	if got := mode(t, filepath.Dir(sock)); !got.IsDir() || got.Perm() != 0o700 {
		t.Errorf("directory mode = %v, want drwx------", got)
	}
	if got := mode(t, sock); got.Type() != fs.ModeSocket || got.Perm() != 0o600 {
		t.Errorf("socket mode = %v, want Srw-------", got)
	}
	if got := l.Addr().String(); got != sock {
		t.Errorf("Addr = %q, want %q", got, sock)
	}
}

// An existing directory that group or others can reach is refused, and left
// as it is.
func TestListenRefusesAnOpenDir(t *testing.T) {
	for _, perm := range []fs.FileMode{0o750, 0o705, 0o701, 0o777} {
		t.Run(perm.String(), func(t *testing.T) {
			dir := filepath.Join(shortDir(t), "run")
			if err := os.Mkdir(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(dir, perm); err != nil {
				t.Fatal(err)
			}
			_, err := Listen(t.Context(), filepath.Join(dir, "dy.sock"), Options{})
			if !errors.Is(err, ErrUnsafeDir) {
				t.Fatalf("Listen = %v, want ErrUnsafeDir", err)
			}
			if got := mode(t, dir).Perm(); got != perm {
				t.Errorf("directory mode changed to %v", got)
			}
		})
	}
}

// A directory owned by another user is refused, however closed it is.
func TestListenRefusesADirOfAnotherUser(t *testing.T) {
	dir := filepath.Join(shortDir(t), "run")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	// The listener is told to run as the next uid, so the directory, made by
	// this test's user, belongs to someone else.
	_, err := listen(t.Context(), filepath.Join(dir, "dy.sock"), os.Geteuid()+1, Options{})
	if !errors.Is(err, ErrUnsafeDir) {
		t.Fatalf("listen = %v, want ErrUnsafeDir", err)
	}
}

// A symbolic link in the directory's place is refused: what it points to can
// change under the server.
func TestListenRefusesASymlinkedDir(t *testing.T) {
	base := shortDir(t)
	target := filepath.Join(base, "real")
	if err := os.Mkdir(target, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(base, "run")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	_, err := Listen(t.Context(), filepath.Join(link, "dy.sock"), Options{})
	if !errors.Is(err, ErrUnsafeDir) {
		t.Fatalf("Listen = %v, want ErrUnsafeDir", err)
	}
}

// A socket file left behind by a server that is gone is ours and answers
// nothing, so it is replaced.
func TestListenReplacesAStaleSocket(t *testing.T) {
	sock := filepath.Join(shortDir(t), "run", "dy.sock")
	old := listenT(t, sock)
	old.unix.SetUnlinkOnClose(false)
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(sock); err != nil {
		t.Fatalf("the stale socket is gone before the test: %v", err)
	}

	listenT(t, sock)
	c, err := dial(t, sock)
	if err != nil {
		t.Fatalf("dial the new socket: %v", err)
	}
	_ = c.Close()
}

// A socket something still answers on is not taken over.
func TestListenRefusesASocketInUse(t *testing.T) {
	sock := filepath.Join(shortDir(t), "run", "dy.sock")
	listenT(t, sock)
	if _, err := Listen(t.Context(), sock, Options{}); !errors.Is(err, ErrInUse) {
		t.Fatalf("second Listen = %v, want ErrInUse", err)
	}
}

// Anything but a socket at the path is left alone.
func TestListenRefusesAFileAtThePath(t *testing.T) {
	dir := filepath.Join(shortDir(t), "run")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	sock := filepath.Join(dir, "dy.sock")
	if err := os.WriteFile(sock, []byte("keep me"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Listen(t.Context(), sock, Options{}); !errors.Is(err, ErrPathTaken) {
		t.Fatalf("Listen = %v, want ErrPathTaken", err)
	}
	if got, err := os.ReadFile(sock); err != nil || string(got) != "keep me" {
		t.Errorf("the file at the path changed: %q, %v", got, err)
	}
}

// A stale socket of another user is not removed.
func TestListenRefusesAStaleSocketOfAnotherUser(t *testing.T) {
	sock := filepath.Join(shortDir(t), "run", "dy.sock")
	old := listenT(t, sock)
	old.unix.SetUnlinkOnClose(false)
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	// listen with the next uid would stop at the directory, so the socket
	// check runs alone, as if the socket belonged to someone else.
	if err := checkSocketPath(t.Context(), sock, os.Geteuid()+1); !errors.Is(err, ErrPathTaken) {
		t.Fatalf("checkSocketPath = %v, want ErrPathTaken", err)
	}
	if _, err := os.Lstat(sock); err != nil {
		t.Errorf("the other user's socket was removed: %v", err)
	}
}

func TestListenRefusesAnEmptyPath(t *testing.T) {
	if _, err := Listen(t.Context(), "", Options{}); err == nil {
		t.Fatal("Listen(\"\") = nil, want an error")
	}
}

// Close removes the socket file.
func TestCloseRemovesTheSocket(t *testing.T) {
	sock := filepath.Join(shortDir(t), "run", "dy.sock")
	l, err := Listen(t.Context(), sock, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(sock); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("after Close, Lstat = %v, want not exist", err)
	}
}

// dial connects to the socket at path.
func dial(t *testing.T, path string) (net.Conn, error) {
	t.Helper()
	var d net.Dialer
	return d.DialContext(context.WithoutCancel(t.Context()), "unix", path)
}
