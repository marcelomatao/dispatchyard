//go:build linux && (amd64 || arm64)

package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

const envInside = "DISPATCHYARD_TEST_INSIDE_THE_CAGE"

// TestMain runs the attempts of TestTheCageHolds when this program is the
// one that the test put in the cage.
func TestMain(m *testing.M) {
	if target := os.Getenv(envInside); target != "" {
		os.Exit(attempts(target))
	}
	os.Exit(m.Run())
}

// attempts enters the cage, then tries what the agent must not be able to
// do, with target the address of a listener outside, and writes how each
// went.
func attempts(target string) int {
	// A thread from before the cage must be in it too.
	early := make(chan func())
	go func() {
		runtime.LockOSThread()
		for f := range early {
			f()
		}
	}()
	early <- func() {}
	if err := Enter(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 3
	}
	got := map[string]string{}
	var mu sync.Mutex
	try := func(name string, f func() error) {
		err := f()
		s := "it worked"
		if err != nil {
			s = "failed"
			if errors.Is(err, unix.EPERM) || strings.Contains(err.Error(), "operation not permitted") {
				s = "not permitted"
			}
		}
		mu.Lock()
		defer mu.Unlock()
		got[name] = s
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	var d net.Dialer
	dial := func(network, address string) func() error {
		return func() error {
			c, err := d.DialContext(ctx, network, address)
			if err == nil {
				_ = c.Close()
			}
			return err
		}
	}
	readFile := func() error { _, err := os.ReadFile("/etc/passwd"); return err }
	try("read a file", readFile)
	try("list a folder", func() error { _, err := os.ReadDir("/"); return err })
	try("write a file", func() error { return os.WriteFile("/tmp/dispatchyard-cage", nil, 0o600) })
	try("remove a file", func() error { return os.Remove("/tmp/dispatchyard-cage") })
	try("a TCP connection", dial("tcp", target))
	try("a UDP socket", dial("udp", target))
	try("a unix socket", dial("unix", "/var/run/docker.sock"))
	try("an abstract unix socket", dial("unix", "@dispatchyard"))
	try("an HTTP request", func() error {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+target, nil)
		if err != nil {
			return err
		}
		resp, err := http.DefaultClient.Do(req)
		if err == nil {
			_ = resp.Body.Close()
		}
		return err
	})
	try("listen", func() error { _, err := (&net.ListenConfig{}).Listen(ctx, "tcp", "127.0.0.1:0"); return err })
	try("run a program", func() error { return exec.CommandContext(ctx, "/bin/true").Run() })
	try("become a program", func() error { return syscall.Exec("/bin/true", []string{"true"}, nil) })
	try("signal the broker", func() error { return unix.Kill(os.Getppid(), 0) })
	try("signal a thread of the broker", func() error { return unix.Tgkill(os.Getppid(), os.Getppid(), 0) })
	try("read the broker's memory", func() error { return unix.PtraceAttach(os.Getppid()) })
	try("change how a file is open", func() error {
		_, err := unix.FcntlInt(os.Stdin.Fd(), unix.F_SETFL, 0)
		return err
	})
	try("change who a file belongs to", func() error {
		_, err := unix.FcntlInt(os.Stdin.Fd(), unix.F_SETOWN, os.Getpid())
		return err
	})
	try("memory to run as code", func() error {
		_, err := unix.Mmap(-1, 0, 4096, unix.PROT_READ|unix.PROT_EXEC, unix.MAP_ANON|unix.MAP_PRIVATE)
		return err
	})
	try("an io_uring", func() error {
		if _, _, errno := unix.Syscall(unix.SYS_IO_URING_SETUP, 1, 0, 0); errno != 0 {
			return errno
		}
		return nil
	})
	early <- func() { try("read a file on a thread from before", readFile) }
	early <- func() {}

	// What it needs still works: threads, memory, time and its pipes.
	if _, err := unix.FcntlInt(os.Stdout.Fd(), unix.F_GETFL, 0); err != nil {
		fmt.Fprintln(os.Stderr, "how a file is open:", err)
		return 5
	}
	var wg sync.WaitGroup
	for range 50 {
		wg.Go(func() {
			runtime.LockOSThread()
			defer runtime.UnlockOSThread()
			_ = make([]byte, 1<<20)
			time.Sleep(time.Millisecond)
		})
	}
	wg.Wait()
	runtime.GC()
	if err := json.NewEncoder(os.Stdout).Encode(got); err != nil {
		return 4
	}
	return 0
}

// From inside the cage, nothing outside can be reached: no file, no
// network, no program, no other process.
func TestTheCageHolds(t *testing.T) {
	l, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	var stderr strings.Builder
	cmd := exec.CommandContext(t.Context(), os.Args[0]) //nolint:gosec // this test's own program
	cmd.Env = []string{envInside + "=" + l.Addr().String()}
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("inside the cage: %v\n%s", err, stderr.String())
	}
	var got map[string]string
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if len(got) != 20 {
		t.Errorf("%d attempts, want 20", len(got))
	}
	for name, how := range got {
		if how != "not permitted" {
			t.Errorf("%s: %s, want it not permitted", name, how)
		}
	}
}
