package local

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"testing"
	"time"
)

// serveHello accepts connections on l until it is closed and writes "hello"
// to each. It returns a function that closes l and waits for the loop to end.
func serveHello(t *testing.T, l net.Listener) (stop func()) {
	t.Helper()
	var wg sync.WaitGroup
	wg.Go(func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			_, _ = c.Write([]byte("hello"))
			_ = c.Close()
		}
	})
	return func() {
		_ = l.Close()
		wg.Wait()
	}
}

// readAll reads what the server sends on c until it closes c. A reset counts
// as the end, since some systems report one when the server closes first.
func readAll(t *testing.T, c net.Conn) string {
	t.Helper()
	if err := c.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	b, err := io.ReadAll(c)
	if err != nil && !errors.Is(err, syscall.ECONNRESET) {
		t.Fatalf("read: %v", err)
	}
	return string(b)
}

// The owner's own connection is accepted and carries the peer's uid and pid.
func TestAcceptTakesTheOwner(t *testing.T) {
	sock := filepath.Join(shortDir(t), "run", "dy.sock")
	l := listenT(t, sock)

	accepted := make(chan net.Conn, 1)
	go func() {
		c, err := l.Accept()
		if err != nil {
			close(accepted)
			return
		}
		accepted <- c
	}()
	client, err := dial(t, sock)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	server, ok := <-accepted
	if !ok {
		t.Fatal("Accept failed")
	}
	defer server.Close()

	peer, ok := PeerOf(server.RemoteAddr())
	if !ok {
		t.Fatalf("PeerOf(%v) found no peer", server.RemoteAddr())
	}
	want := Peer{UID: uint32(os.Geteuid()), PID: os.Getpid()} //nolint:gosec // uids fit in 32 bits
	if peer != want {
		t.Errorf("peer = %+v, want %+v", peer, want)
	}
	if peer.Network() != "unix" {
		t.Errorf("peer network = %q, want unix", peer.Network())
	}
}

// A peer that is not the server's user is cut off before anything is served,
// the refusal is logged with its uid, and the listener goes on accepting.
func TestAcceptRefusesAnotherUser(t *testing.T) {
	sock := filepath.Join(shortDir(t), "run", "dy.sock")
	var logged bytes.Buffer
	log := slog.New(slog.NewJSONHandler(&logged, nil))
	// A listener that expects the next uid sees this test's own process as
	// another user.
	l, err := listenUnchecked(t, sock, os.Geteuid()+1, log)
	if err != nil {
		t.Fatal(err)
	}
	stop := serveHello(t, l)

	for range 2 {
		c, err := dial(t, sock)
		if err != nil {
			t.Fatal(err)
		}
		if got := readAll(t, c); got != "" {
			t.Errorf("a refused peer read %q, want nothing", got)
		}
		_ = c.Close()
	}
	stop()

	lines := bytes.Split(bytes.TrimSpace(logged.Bytes()), []byte("\n"))
	if len(lines) != 2 {
		t.Fatalf("logged %d lines, want 2:\n%s", len(lines), logged.String())
	}
	var line struct {
		Level string `json:"level"`
		Msg   string `json:"msg"`
		UID   int    `json:"uid"`
	}
	if err := json.Unmarshal(lines[0], &line); err != nil {
		t.Fatal(err)
	}
	if line.Level != "WARN" || line.Msg != "refused a connection from another user" || line.UID != os.Geteuid() {
		t.Errorf("log line = %s, want a warning with uid %d", lines[0], os.Geteuid())
	}
}

func TestPeerOfAnotherAddress(t *testing.T) {
	if _, ok := PeerOf(&net.UnixAddr{Name: "x", Net: "unix"}); ok {
		t.Error("PeerOf(a unix address) found a peer")
	}
	if _, ok := PeerOf(nil); ok {
		t.Error("PeerOf(nil) found a peer")
	}
}

func TestPeerString(t *testing.T) {
	if got := (Peer{UID: 501, PID: 42}).String(); got != "uid=501 pid=42" {
		t.Errorf("String = %q", got)
	}
}

// listenUnchecked listens on path as uid, past the directory check, which
// would refuse a directory of the test's own user.
func listenUnchecked(t *testing.T, path string, uid int, log *slog.Logger) (*Listener, error) {
	t.Helper()
	l, err := listen(t.Context(), path, os.Geteuid(), Options{Logger: log})
	if err != nil {
		return nil, err
	}
	l.uid = uid
	return l, nil
}

// lockedBuffer is a bytes.Buffer safe for a logger writing from the accept
// loop while the test reads.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}
