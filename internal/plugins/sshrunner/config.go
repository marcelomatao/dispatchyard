// Package sshrunner is the runner plugin for machines reached over ssh:
// it runs each leased step on its machine in a systemd scope of the
// login user's own manager, held at the lease's caps, and streams what
// the step writes. It never runs a step on a machine whose host key the
// admin did not grant.
package sshrunner

import (
	_ "embed"
	"errors"
	"fmt"
	"net"
	"os"
	"strings"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

// The plugin's name, kind and version, as its manifest gives them.
const (
	Name    = "ssh"
	Kind    = "runner"
	Version = "0.1.0"
)

// Manifest is the plugin's manifest, which its publisher signs with its
// program and ships beside it as PROGRAM.manifest.json.
//
//go:embed manifest.json
var Manifest []byte

// machine is where one machine is reached: a login user and an address.
type machine struct {
	user, addr string
}

// config is what the runner was granted.
type config struct {
	machines map[string]machine
	hostKey  ssh.HostKeyCallback
	signer   ssh.Signer
}

// configure checks the grants: machines, known_hosts and key.
func configure(g map[string]string, knownHostsFile string) (*config, error) {
	machines, err := parseMachines(g["machines"])
	if err != nil {
		return nil, err
	}
	signer, err := ssh.ParsePrivateKey([]byte(g["key"]))
	if err != nil {
		return nil, errors.New("sshrunner: key is not an unencrypted private key ssh can read")
	}
	if strings.TrimSpace(g["known_hosts"]) == "" {
		return nil, errors.New("sshrunner: known_hosts is empty: no machine's host key is known")
	}
	if err := os.WriteFile(knownHostsFile, []byte(g["known_hosts"]+"\n"), 0o600); err != nil {
		return nil, fmt.Errorf("sshrunner: %w", err)
	}
	hostKey, err := knownhosts.New(knownHostsFile)
	if err != nil {
		return nil, fmt.Errorf("sshrunner: known_hosts: %w", err)
	}
	return &config{machines: machines, hostKey: hostKey, signer: signer}, nil
}

// parseMachines reads lines of name=user@host[:port]; the port is 22
// when not given.
func parseMachines(s string) (map[string]machine, error) {
	out := map[string]machine{}
	for line := range strings.Lines(s) {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		name, where, ok := strings.Cut(line, "=")
		user, host, ok2 := strings.Cut(where, "@")
		if !ok || !ok2 || !isWord(name) || !isWord(user) || !isWord(host) || out[name] != (machine{}) {
			return nil, fmt.Errorf("sshrunner: machines: %q is not one new name=user@host[:port]", line)
		}
		if _, _, err := net.SplitHostPort(host); err != nil {
			host = net.JoinHostPort(strings.Trim(host, "[]"), "22")
		}
		out[name] = machine{user: user, addr: host}
	}
	if len(out) == 0 {
		return nil, errors.New("sshrunner: machines names no machine")
	}
	return out, nil
}

// isWord reports whether s is non-empty and has no space or control
// character in it.
func isWord(s string) bool {
	return s != "" && !strings.ContainsFunc(s, func(r rune) bool { return r <= ' ' || r == 0x7f })
}
