// Package sshrunner is the runner plugin for machines reached over ssh:
// it runs each leased step on its machine in a systemd scope of the
// login user's own manager, held at the lease's caps, and streams what
// the step writes. It never runs a step on a machine whose host key the
// admin did not grant.
package sshrunner

import (
	"crypto/hmac"
	"crypto/sha1" //nolint:gosec // known_hosts hashes names with HMAC-SHA1
	_ "embed"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"slices"
	"strings"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"

	"github.com/marcelomatao/dispatchyard/internal/plugins"
	"github.com/marcelomatao/dispatchyard/internal/plugins/runner"
	"github.com/marcelomatao/dispatchyard/internal/stepsign"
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

// machine is where one machine is reached: a login user and an address,
// and the algorithms of its granted host keys, which the runner asks the
// machine for so it does not offer a key of another kind.
type machine struct {
	user, addr string
	algos      []string
}

// config is what the runner was granted.
type config struct {
	machines map[string]machine
	hostKey  ssh.HostKeyCallback
	signer   ssh.Signer
	// steps checks that an agent signed each step.
	steps *stepsign.Checker
	// floor is the least a step is held at.
	floor runner.Floor
}

// configure checks the grants: machines, known_hosts, key, step_keys and
// min_caps.
func configure(g map[string]string, knownHostsFile string) (*config, error) {
	machines, err := parseMachines(g["machines"])
	if err != nil {
		return nil, err
	}
	steps, err := stepsign.NewChecker(g["step_keys"], nil)
	if err != nil {
		return nil, fmt.Errorf("sshrunner: %w", err)
	}
	floor, err := runner.ParseFloor(g["min_caps"])
	if err != nil {
		return nil, fmt.Errorf("sshrunner: %w", err)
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
	for name, m := range machines {
		if m.algos, err = hostKeyAlgorithms(g["known_hosts"], m.addr); err != nil {
			return nil, err
		}
		if len(m.algos) == 0 {
			return nil, fmt.Errorf("sshrunner: known_hosts holds no key for machine %s at %s", name, m.addr)
		}
		machines[name] = m
	}
	return &config{machines: machines, hostKey: hostKey, signer: signer, steps: steps, floor: floor}, nil
}

// hostKeyAlgorithms are the algorithms of the keys lines grant addr, by
// its plain or hashed name; lines that name hosts by a pattern, mark a
// certificate authority or revoke a key give none.
func hostKeyAlgorithms(lines, addr string) ([]string, error) {
	name := knownhosts.Normalize(addr)
	var algos []string
	rest := []byte(lines)
	for len(rest) > 0 {
		var marker string
		var hosts []string
		var key ssh.PublicKey
		var err error
		marker, hosts, key, _, rest, err = ssh.ParseKnownHosts(rest)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("sshrunner: known_hosts: %w", err)
		}
		if marker != "" || !slices.ContainsFunc(hosts, func(h string) bool { return namesHost(h, name) }) {
			continue
		}
		if key.Type() == ssh.KeyAlgoRSA {
			// Not ssh-rsa, whose signatures are SHA-1.
			algos = append(algos, ssh.KeyAlgoRSASHA512, ssh.KeyAlgoRSASHA256)
		} else {
			algos = append(algos, key.Type())
		}
	}
	return algos, nil
}

// namesHost reports whether pattern, from a known_hosts line, is name or
// its hash.
func namesHost(pattern, name string) bool {
	salt64, hash64, ok := strings.Cut(strings.TrimPrefix(pattern, "|1|"), "|")
	if !strings.HasPrefix(pattern, "|1|") || !ok {
		return pattern == name
	}
	salt, err1 := base64.StdEncoding.DecodeString(salt64)
	hash, err2 := base64.StdEncoding.DecodeString(hash64)
	if err1 != nil || err2 != nil {
		return false
	}
	mac := hmac.New(sha1.New, salt)
	mac.Write([]byte(name))
	return hmac.Equal(mac.Sum(nil), hash)
}

// parseMachines reads lines of name=user@host[:port]; the port is 22
// when not given. A machine named customer/name is that customer's alone.
func parseMachines(s string) (map[string]machine, error) {
	out := map[string]machine{}
	for line := range strings.Lines(s) {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		name, where, ok := strings.Cut(line, "=")
		user, host, ok2 := strings.Cut(where, "@")
		_, _, named := plugins.GrantName(name)
		if !ok || !ok2 || !named || !isWord(name) || !isWord(user) || !isWord(host) || out[name].addr != "" {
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
