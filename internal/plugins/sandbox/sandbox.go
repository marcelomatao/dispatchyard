// Package sandbox keeps a plugin to what it needs. A plugin runs as the
// broker's own user, so without it the plugin could read every file the
// broker can. Restrict, which the broker's binary runs between starting
// and becoming the plugin (dispatchyard plugins sandbox), limits the
// process and every program it becomes to its own directory and a few
// system files, with Landlock, and its TCP connections to the ports of
// its network grants, where the kernel can.
package sandbox

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"path/filepath"
	"strconv"
)

// ErrUnsupported is a kernel or system that cannot sandbox a plugin.
var ErrUnsupported = errors.New("sandbox: this system cannot sandbox a plugin (Linux 5.13 or later with Landlock is needed)")

// System are the files and directories every plugin may read, where they
// exist: TLS roots, name resolution, time zones and shared libraries.
// None holds a secret, so the TLS roots are named one by one: the
// directories above them, /etc/ssl and /etc/pki, also hold private keys.
var System = []string{
	"/etc/ssl/certs", "/etc/ssl/cert.pem", "/etc/ssl/ca-bundle.pem",
	"/etc/pki/tls/certs", "/etc/pki/tls/cert.pem", "/etc/pki/tls/cacert.pem", "/etc/pki/ca-trust/extracted",
	"/etc/ca-certificates/extracted", "/usr/share/ca-certificates", "/usr/local/share/ca-certificates",
	"/etc/resolv.conf", "/etc/hosts", "/etc/nsswitch.conf",
	"/etc/localtime", "/usr/share/zoneinfo", "/lib", "/lib64", "/usr/lib", "/usr/lib64",
}

// Rules is what a sandboxed plugin may reach.
type Rules struct {
	// Dir is the plugin's own directory: its program and its socket.
	Dir string
	// Read are files and directories it may read, beyond System.
	Read []string
	// TCP are the ports it may connect to. With none, it may connect to
	// none; DNS's port 53 is always allowed.
	TCP []uint16
}

// Args returns r as the flags of dispatchyard plugins sandbox.
func (r Rules) Args() []string {
	args := []string{"--dir", r.Dir}
	for _, p := range r.Read {
		args = append(args, "--read", p)
	}
	for _, p := range r.TCP {
		args = append(args, "--tcp", strconv.Itoa(int(p)))
	}
	return args
}

// Parse reads the rules from args as Args writes them, and returns them
// with what follows them: the program and its arguments.
func Parse(args []string) (Rules, []string, error) {
	fs := flag.NewFlagSet("sandbox", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var r Rules
	fs.StringVar(&r.Dir, "dir", "", "")
	fs.Func("read", "", func(s string) error { r.Read = append(r.Read, s); return nil })
	fs.Func("tcp", "", func(s string) error {
		p, err := strconv.ParseUint(s, 10, 16)
		if err != nil || p == 0 {
			return fmt.Errorf("not a port: %q", s)
		}
		r.TCP = append(r.TCP, uint16(p))
		return nil
	})
	if err := fs.Parse(args); err != nil {
		return Rules{}, nil, err
	}
	for _, p := range append([]string{r.Dir}, r.Read...) {
		if !filepath.IsAbs(p) || filepath.Clean(p) != p {
			return Rules{}, nil, fmt.Errorf("sandbox: %q is not a clean absolute path", p)
		}
	}
	if fs.NArg() == 0 {
		return Rules{}, nil, errors.New("sandbox: no program to run")
	}
	return r, fs.Args(), nil
}
