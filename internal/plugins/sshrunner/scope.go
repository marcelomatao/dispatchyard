package sshrunner

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"syscall"

	sddbus "github.com/coreos/go-systemd/v22/dbus"
	"github.com/godbus/dbus/v5"
	"golang.org/x/crypto/ssh"

	runnerv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/plugin/runner/v1"
)

// New returns a runner that runs steps once it is configured, writing
// the granted host keys to knownHosts, a file in a folder only it uses.
func New(knownHosts string) *Runner {
	return &Runner{knownHosts: knownHosts, scopes: openSystemd, setupTimeout: defaultSetupTimeout, giveUpAfter: defaultGiveUpAfter, marks: userMarks}
}

// systemd is the login user's manager on a machine, reached through its
// private socket over the ssh connection, so the machine needs no bus
// daemon and the runner no root.
type systemd struct{ conn *sddbus.Conn }

// openSystemd reaches the manager of the user c logged in as.
func openSystemd(ctx context.Context, c *ssh.Client) (scopes, error) {
	uid, err := output(c, "id -u")
	if err != nil {
		return nil, fmt.Errorf("sshrunner: the login user's id: %w", err)
	}
	if uid == "" || strings.Trim(uid, "0123456789") != "" {
		return nil, fmt.Errorf("sshrunner: the login user's id is %q", uid)
	}
	path := "/run/user/" + uid + "/systemd/private"
	conn, err := sddbus.NewConnection(func() (*dbus.Conn, error) {
		nc, err := c.DialContext(ctx, "unix", path)
		if err != nil {
			return nil, err
		}
		dc, err := dbus.NewConn(nc)
		if err != nil {
			return nil, errors.Join(err, nc.Close())
		}
		if err := dc.Auth([]dbus.Auth{dbus.AuthExternal(uid)}); err != nil {
			return nil, errors.Join(err, dc.Close())
		}
		return dc, nil
	})
	if err != nil {
		return nil, fmt.Errorf("sshrunner: the login user's systemd at %s (is it lingering?): %w", path, err)
	}
	return &systemd{conn: conn}, nil
}

// output runs cmd on c and returns what it wrote, trimmed.
func output(c *ssh.Client, cmd string) (string, error) {
	s, err := c.NewSession()
	if err != nil {
		return "", err
	}
	defer func() { _ = s.Close() }()
	b, err := s.Output(cmd)
	return strings.TrimSpace(string(b)), err
}

func (s *systemd) start(ctx context.Context, unit string, pid uint32, caps *runnerv1.Caps) error {
	props := []sddbus.Property{sddbus.PropDescription("Dispatchyard step " + unit), sddbus.PropPids(pid)}
	if m := caps.GetMemoryHighBytes(); m > 0 {
		props = append(props, sddbus.Property{Name: "MemoryHigh", Value: dbus.MakeVariant(m)})
	}
	if c := caps.GetCpuMillis(); c > 0 {
		// A thousandth of a core is a millisecond of processor time each second.
		props = append(props, sddbus.Property{Name: "CPUQuotaPerSecUSec", Value: dbus.MakeVariant(c * 1000)})
	}
	ctx, cancel := context.WithTimeout(ctx, scopeTimeout)
	defer cancel()
	done := make(chan string, 1)
	if _, err := s.conn.StartTransientUnitContext(ctx, unit, "fail", props, done); err != nil {
		return fmt.Errorf("sshrunner: start scope %s: %w", unit, err)
	}
	select {
	case result := <-done:
		if result != "done" {
			return fmt.Errorf("sshrunner: start scope %s: %s", unit, result)
		}
		return nil
	case <-ctx.Done():
		return fmt.Errorf("sshrunner: start scope %s: %w", unit, ctx.Err())
	}
}

func (s *systemd) memory(ctx context.Context, unit string) uint64 {
	// MemoryPeak is the true peak where the manager has it; otherwise the
	// caller samples MemoryCurrent.
	for _, name := range []string{"MemoryPeak", "MemoryCurrent"} {
		p, err := s.conn.GetUnitTypePropertyContext(ctx, unit, "Scope", name)
		if err != nil {
			continue
		}
		if v, ok := p.Value.Value().(uint64); ok && v > 0 && v != math.MaxUint64 {
			return v
		}
	}
	return 0
}

func (s *systemd) kill(ctx context.Context, unit string, sig syscall.Signal) error {
	return s.conn.KillUnitWithTarget(ctx, unit, sddbus.All, int32(sig)) //nolint:gosec // a signal's number fits
}

func (s *systemd) close() { s.conn.Close() }
