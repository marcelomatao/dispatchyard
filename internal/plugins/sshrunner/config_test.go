package sshrunner

import (
	"bufio"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/rsa"
	"encoding/pem"
	"errors"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

func TestParseMachinesReadsOneMachineALine(t *testing.T) {
	got, err := parseMachines("builder-1=dy@192.0.2.5\n# a comment\n\n  b2=ci@[::1]:2222 \nb3=u@host.example:22\nacme/b3=a@acme.example\n")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]machine{
		"builder-1": {user: "dy", addr: "192.0.2.5:22"},
		"b2":        {user: "ci", addr: "[::1]:2222"},
		"b3":        {user: "u", addr: "host.example:22"},
		"acme/b3":   {user: "a", addr: "acme.example:22"},
	}
	for name, m := range want {
		if got[name].user != m.user || got[name].addr != m.addr {
			t.Errorf("machine %s = %+v, want %+v", name, got[name], m)
		}
	}
	if len(got) != len(want) {
		t.Errorf("read %d machines, want %d: %+v", len(got), len(want), got)
	}
}

func TestParseMachinesRefusesWhatNamesNoMachine(t *testing.T) {
	for _, s := range []string{"", "# only a comment", "builder-1", "builder-1=192.0.2.5",
		"=dy@192.0.2.5", "a=dy@h\na=dy@h2", "a=@h", "a=dy@",
		// A name is one machine's, or one customer's.
		"/a=dy@h", "acme/=dy@h", "x/y/z=dy@h",
		// Spaces inside a line would name a machine nobody meant.
		"builder-2 = ci@h", "a=d y@h"} {
		if _, err := parseMachines(s); err == nil {
			t.Errorf("parseMachines(%q) took it", s)
		}
	}
}

func TestConfigureNeedsAKeyAndTheHostKeys(t *testing.T) {
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	block, err := ssh.MarshalPrivateKey(priv, "")
	if err != nil {
		t.Fatal(err)
	}
	key := string(pem.EncodeToMemory(block))
	signer, _ := ssh.NewSignerFromKey(priv)
	hosts := "[127.0.0.1]:2222 " + strings.TrimSpace(string(ssh.MarshalAuthorizedKey(signer.PublicKey())))
	file := filepath.Join(t.TempDir(), "known_hosts")
	good := map[string]string{"machines": "m=dy@127.0.0.1:2222", "key": key, "known_hosts": hosts, "step_keys": "none"}
	if _, err := configure(good, file); err != nil {
		t.Fatalf("configure = %v", err)
	}
	for need, bad := range map[string]string{"key": "not a key", "known_hosts": " \n", "machines": "", "step_keys": "acme=short"} {
		g := map[string]string{}
		for k, v := range good {
			g[k] = v
		}
		g[need] = bad
		if _, err := configure(g, file); err == nil {
			t.Errorf("configure took %s = %q", need, bad)
		}
	}
}

// The remote command, run by a shell as sshd would run it, passes each
// word to the step as it was, whatever a shell would make of it, once
// the gate opens.
func TestRemoteCommandPassesEachWordAsItIs(t *testing.T) {
	argv := []string{"printf", "[%s]", "a b", "it's", "$HOME", "`id`", `\"`, "", "*"}
	cmd := exec.CommandContext(t.Context(), "sh", "-c", remoteCommand(argv))
	cmd.Stdin = strings.NewReader("go\n")
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	pid, rest, _ := strings.Cut(string(out), "\n")
	if n, ok := strings.CutPrefix(pid, pidMark); !ok || n == "" || strings.Trim(n, "0123456789") != "" {
		t.Errorf("the first line is %q, not the step's process id", pid)
	}
	if want := "[a b][it's][$HOME][`id`][\\\"][][*]"; rest != want {
		t.Errorf("the step printed %q, want %q", rest, want)
	}
}

// The step does not start until the gate opens.
func TestRemoteCommandWaitsForTheGate(t *testing.T) {
	cmd := exec.CommandContext(t.Context(), "sh", "-c", remoteCommand([]string{"echo", "ran"}))
	cmd.Stdin = strings.NewReader("")
	out, err := cmd.Output()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != gateFailed || strings.Contains(string(out), "ran") {
		t.Errorf("with the gate shut: %v, %q; want exit %d and no step", err, out, gateFailed)
	}
}

// A machine is asked for the kinds of host key granted for it, by its
// plain or hashed name; a machine with none granted is refused.
func TestHostKeyAlgorithmsAreTheGrantedKinds(t *testing.T) {
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	ed, _ := ssh.NewSignerFromKey(priv)
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	rs, _ := ssh.NewSignerFromKey(rsaKey)
	line := func(host string, k ssh.Signer) string {
		return host + " " + strings.TrimSpace(string(ssh.MarshalAuthorizedKey(k.PublicKey())))
	}
	lines := strings.Join([]string{
		line(knownhosts.HashHostname("192.0.2.5"), ed),
		line("[192.0.2.6]:2222", rs),
		line("192.0.2.*", ed),
		"@revoked " + line("192.0.2.7", ed),
	}, "\n")
	for addr, want := range map[string][]string{
		"192.0.2.5:22":   {ssh.KeyAlgoED25519},
		"192.0.2.6:2222": {ssh.KeyAlgoRSASHA512, ssh.KeyAlgoRSASHA256},
		"192.0.2.7:22":   nil,
		"192.0.2.6:22":   nil,
	} {
		got, err := hostKeyAlgorithms(lines, addr)
		if err != nil || !slices.Equal(got, want) {
			t.Errorf("%s: %v, %v; want %v", addr, got, err, want)
		}
	}
	file := filepath.Join(t.TempDir(), "known_hosts")
	_, key := testKey(t)
	if _, err := configure(map[string]string{"machines": "m=dy@192.0.2.7", "known_hosts": lines, "key": key, "step_keys": "none"}, file); err == nil ||
		!strings.Contains(err.Error(), "no key for machine m") {
		t.Errorf("a machine with no host key granted: %v", err)
	}
}

// The step's process id is read past what a login shell's start-up files
// print, and a shell that prints without end is refused.
func TestPidOfSkipsWhatTheLoginShellPrints(t *testing.T) {
	pid, err := pidOf(bufio.NewReader(strings.NewReader("Welcome!\n12345\n" + pidMark + "42\nstep output\n")))
	if err != nil || pid != 42 {
		t.Errorf("pidOf = %d, %v; want 42", pid, err)
	}
	if _, err := pidOf(bufio.NewReader(strings.NewReader(strings.Repeat("x\n", maxBeforeGate)))); err == nil {
		t.Error("a shell that printed without end was not refused")
	}
	if _, err := pidOf(bufio.NewReader(strings.NewReader(pidMark + "0\n"))); err == nil {
		t.Error("process id 0 was taken")
	}
}
