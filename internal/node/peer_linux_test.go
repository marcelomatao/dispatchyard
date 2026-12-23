package node

import (
	"net"
	"os"
	"path/filepath"
	"testing"
)

// The kernel names the process that connected: here, this one.
func TestPeerPID(t *testing.T) {
	var lc net.ListenConfig
	ln, err := lc.Listen(t.Context(), "unix", filepath.Join(t.TempDir(), "s"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	got := make(chan int, 1)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			got <- -1
			return
		}
		defer func() { _ = conn.Close() }()
		pid, err := peerPID(conn)
		if err != nil {
			pid = -1
		}
		got <- pid
	}()
	var d net.Dialer
	conn, err := d.DialContext(t.Context(), "unix", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if pid := <-got; pid != os.Getpid() {
		t.Errorf("peerPID = %d, want %d", pid, os.Getpid())
	}
	tcp, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tcp.Close() }()
	c2, err := d.DialContext(t.Context(), "tcp", tcp.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c2.Close() }()
	if _, err := peerPID(c2); err == nil {
		t.Error("peerPID of a TCP connection")
	}
}
