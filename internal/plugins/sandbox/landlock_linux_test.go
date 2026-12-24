package sandbox

import (
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

// TestSandboxHelperProcess restricts itself as the rules in its
// environment say, then tries what the test asks and prints what it
// could do; it does nothing in a plain test run.
func TestSandboxHelperProcess(t *testing.T) {
	if os.Getenv("DY_SANDBOX_HELPER") != "1" {
		return
	}
	runtime.LockOSThread()
	var r Rules
	if err := json.Unmarshal([]byte(os.Getenv("DY_SANDBOX_RULES")), &r); err != nil {
		os.Exit(3)
	}
	if err := Restrict(r); err != nil {
		os.Exit(4)
	}
	got := map[string]bool{}
	for _, p := range strings.Split(os.Getenv("DY_SANDBOX_READ"), ",") {
		_, err := os.ReadFile(p)
		got["read "+filepath.Base(p)] = err == nil
	}
	var lc net.ListenConfig
	ln, err := lc.Listen(t.Context(), "unix", filepath.Join(r.Dir, "plugin.sock"))
	got["listen"] = err == nil
	got["write own"] = os.WriteFile(filepath.Join(r.Dir, "known_hosts"), []byte("x"), 0o600) == nil
	got["write elsewhere"] = os.WriteFile(filepath.Join(filepath.Dir(r.Dir), "planted"), []byte("x"), 0o600) == nil
	if err == nil {
		_ = ln.Close()
	}
	for _, addr := range strings.Split(os.Getenv("DY_SANDBOX_DIAL"), ",") {
		var d net.Dialer
		c, err := d.DialContext(t.Context(), "tcp", addr)
		got["dial "+addr] = err == nil
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
		}
		if err == nil {
			_ = c.Close()
		}
	}
	_ = json.NewEncoder(os.Stdout).Encode(got)
	os.Exit(0)
}

// A sandboxed plugin reads its own directory and what it was granted,
// makes its socket there, and connects only to its ports; it reads no
// other file of its user's.
func TestRestrict(t *testing.T) {
	abi := ABI()
	if abi < 1 {
		t.Skip("this kernel has no Landlock")
	}
	root := t.TempDir()
	dir, granted := filepath.Join(root, "plugin"), filepath.Join(root, "granted")
	for _, d := range []string{dir} {
		if err := os.Mkdir(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	own, secret := filepath.Join(dir, "own"), filepath.Join(root, "secret")
	for _, f := range []string{own, granted, secret} {
		if err := os.WriteFile(f, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	open, closed := listen(t), listen(t)
	r := Rules{Dir: dir, Read: []string{granted}, TCP: []uint16{port(t, open)}}
	b, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestSandboxHelperProcess$") //nolint:gosec // the test binary
	cmd.Env = append(os.Environ(), "DY_SANDBOX_HELPER=1", "DY_SANDBOX_RULES="+string(b),
		"DY_SANDBOX_READ="+strings.Join([]string{own, granted, secret}, ","),
		"DY_SANDBOX_DIAL="+open.Addr().String()+","+closed.Addr().String())
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	t.Log(stderr.String())
	if err != nil {
		t.Fatalf("the helper: %v\n%s", err, out)
	}
	var got map[string]bool
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	want := map[string]bool{"read own": true, "read granted": true, "read secret": false, "listen": true,
		"write own": true, "write elsewhere": false}
	if abi >= 4 {
		want["dial "+open.Addr().String()] = true
		want["dial "+closed.Addr().String()] = false
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s: %v, want %v (Landlock ABI %d)", k, got[k], v, abi)
		}
	}
}

func listen(t *testing.T) net.Listener {
	t.Helper()
	var lc net.ListenConfig
	ln, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			_ = c.Close()
		}
	}()
	return ln
}

func port(t *testing.T, ln net.Listener) uint16 {
	t.Helper()
	_, p, _ := net.SplitHostPort(ln.Addr().String())
	n, err := strconv.ParseUint(p, 10, 16)
	if err != nil {
		t.Fatal(err)
	}
	return uint16(n)
}
