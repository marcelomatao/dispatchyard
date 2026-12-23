package sshrunner

import (
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/pem"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"testing"

	"golang.org/x/crypto/ssh"

	runnerv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/plugin/runner/v1"
)

// testSSHD is a small ssh server on loopback that stands in for a
// machine: it lets in one key, runs each command with sh in a process
// group of its own, as this test's user, and forwards to unix sockets as
// OpenSSH does.
type testSSHD struct {
	addr    string
	hostKey ssh.PublicKey
	ln      net.Listener
	wg      sync.WaitGroup
	mu      sync.Mutex
	conns   []net.Conn
	// shell is the login shell commands are told they run in.
	shell string
}

// testKey is a new ed25519 key, as a signer and as the PEM a grant holds.
func testKey(t *testing.T) (ssh.Signer, string) {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	block, err := ssh.MarshalPrivateKey(priv, "")
	if err != nil {
		t.Fatal(err)
	}
	return signer, string(pem.EncodeToMemory(block))
}

// startSSHD serves until the test ends, letting in only client, with an
// ed25519 host key and any others given.
func startSSHD(t *testing.T, client ssh.PublicKey, others ...ssh.Signer) *testSSHD {
	t.Helper()
	host, _ := testKey(t)
	cfg := &ssh.ServerConfig{PublicKeyCallback: func(_ ssh.ConnMetadata, k ssh.PublicKey) (*ssh.Permissions, error) {
		if string(k.Marshal()) != string(client.Marshal()) {
			return nil, errors.New("not the runner's key")
		}
		return &ssh.Permissions{}, nil
	}}
	cfg.AddHostKey(host)
	for _, k := range others {
		cfg.AddHostKey(k)
	}
	var lc net.ListenConfig
	ln, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	d := &testSSHD{addr: ln.Addr().String(), hostKey: host.PublicKey(), ln: ln, shell: "/bin/sh"}
	d.wg.Go(func() {
		for {
			nc, err := ln.Accept()
			if err != nil {
				return
			}
			d.mu.Lock()
			d.conns = append(d.conns, nc)
			d.mu.Unlock()
			d.wg.Go(func() { d.serve(nc, cfg) })
		}
	})
	t.Cleanup(func() {
		_ = ln.Close()
		d.mu.Lock()
		for _, c := range d.conns {
			_ = c.Close()
		}
		d.mu.Unlock()
		d.wg.Wait()
	})
	return d
}

// grants are the runner's grants to reach d as the machine named name.
func (d *testSSHD) grants(name, key string) map[string]string {
	host, port, _ := net.SplitHostPort(d.addr)
	return map[string]string{
		"machines":    name + "=tester@" + d.addr,
		"known_hosts": "[" + host + "]:" + port + " " + strings.TrimSpace(string(ssh.MarshalAuthorizedKey(d.hostKey))),
		"key":         key,
		"ssh":         d.addr,
	}
}

func (d *testSSHD) serve(nc net.Conn, cfg *ssh.ServerConfig) {
	conn, chans, reqs, err := ssh.NewServerConn(nc, cfg)
	if err != nil {
		_ = nc.Close()
		return
	}
	defer func() { _ = conn.Close() }()
	go ssh.DiscardRequests(reqs)
	for nch := range chans {
		switch nch.ChannelType() {
		case "session":
			ch, reqs, err := nch.Accept()
			if err == nil {
				d.wg.Go(func() { d.session(ch, reqs) })
			}
		case "direct-streamlocal@openssh.com":
			var to struct {
				Path      string
				Reserved0 string
				Reserved1 uint32
			}
			err := ssh.Unmarshal(nch.ExtraData(), &to)
			var uc net.Conn
			if err == nil {
				var dialer net.Dialer
				uc, err = dialer.DialContext(context.Background(), "unix", to.Path)
			}
			if err != nil {
				_ = nch.Reject(ssh.ConnectionFailed, err.Error())
				continue
			}
			ch, reqs, err := nch.Accept()
			if err != nil {
				_ = uc.Close()
				continue
			}
			go ssh.DiscardRequests(reqs)
			d.wg.Go(func() { forward(ch, uc) })
		default:
			_ = nch.Reject(ssh.UnknownChannelType, "not served")
		}
	}
}

// drop ends every connection, as a network that fails would.
func (d *testSSHD) drop() {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, c := range d.conns {
		_ = c.Close()
	}
}

func forward(ch ssh.Channel, uc net.Conn) {
	go func() { _, _ = io.Copy(uc, ch); _ = uc.(*net.UnixConn).CloseWrite() }()
	_, _ = io.Copy(ch, uc)
	_ = ch.Close()
	_ = uc.Close()
}

// session runs the one command a session asks for, with sh, and reports
// how it ended as sshd does.
func (d *testSSHD) session(ch ssh.Channel, reqs <-chan *ssh.Request) {
	defer func() { _ = ch.Close() }()
	for req := range reqs {
		if req.Type != "exec" {
			_ = req.Reply(false, nil)
			continue
		}
		var cmdline struct{ Command string }
		if ssh.Unmarshal(req.Payload, &cmdline) != nil {
			_ = req.Reply(false, nil)
			continue
		}
		_ = req.Reply(true, nil)
		cmd := exec.CommandContext(context.Background(), "sh", "-c", cmdline.Command) //nolint:gosec // the test's own commands
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		cmd.Env = append(os.Environ(), "SHELL="+d.shell)
		stdin, _ := cmd.StdinPipe()
		cmd.Stdout, cmd.Stderr = ch, ch.Stderr()
		if err := cmd.Start(); err != nil {
			_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{127}))
			return
		}
		go func() { _, _ = io.Copy(stdin, ch); _ = stdin.Close() }()
		err := cmd.Wait()
		var exit *exec.ExitError
		switch {
		case errors.As(err, &exit) && exit.Sys().(syscall.WaitStatus).Signaled():
			sig := exit.Sys().(syscall.WaitStatus).Signal()
			name := strings.TrimPrefix(strings.ToUpper(unixSignalName(sig)), "SIG")
			_, _ = ch.SendRequest("exit-signal", false, ssh.Marshal(struct {
				Signal     string
				CoreDumped bool
				Error      string
				Lang       string
			}{Signal: name}))
		default:
			_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{uint32(cmd.ProcessState.ExitCode())})) //nolint:gosec // an exit code
		}
		return
	}
}

func unixSignalName(sig syscall.Signal) string {
	switch sig {
	case syscall.SIGTERM:
		return "TERM"
	case syscall.SIGKILL:
		return "KILL"
	}
	return sig.String()
}

// fakeScopes stands in for the user's manager where no systemd runs: it
// records each scope and sends a kill to the step's process group.
type fakeScopes struct {
	mu     sync.Mutex
	pids   map[string]uint32
	caps   map[string]*runnerv1.Caps
	kills  []syscall.Signal
	refuse error
	// deaf drops every kill, as a manager that does not answer.
	deaf bool
	// onStart runs as each scope is made.
	onStart func()
}

func (f *fakeScopes) start(_ context.Context, unit string, pid uint32, caps *runnerv1.Caps) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.refuse != nil {
		return f.refuse
	}
	if f.onStart != nil {
		f.onStart()
	}
	if f.pids == nil {
		f.pids, f.caps = map[string]uint32{}, map[string]*runnerv1.Caps{}
	}
	f.pids[unit], f.caps[unit] = pid, caps
	return nil
}

func (f *fakeScopes) memory(context.Context, string) uint64 { return 42 << 20 }

func (f *fakeScopes) kill(_ context.Context, unit string, sig syscall.Signal) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.kills = append(f.kills, sig)
	if f.deaf || f.pids[unit] == 0 {
		return nil
	}
	return syscall.Kill(-int(f.pids[unit]), sig)
}

func (f *fakeScopes) close() {}

// started reports whether unit was made.
func (f *fakeScopes) started(unit string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.pids[unit] != 0
}

func ecdsaKey() (*ecdsa.PublicKey, *ecdsa.PrivateKey, error) {
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, err
	}
	return &k.PublicKey, k, nil
}
