package sshrunner

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"errors"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"
)

func TestParseMachinesReadsOneMachineALine(t *testing.T) {
	got, err := parseMachines("builder-1=dy@10.0.0.5\n# a comment\n\n  b2=ci@[::1]:2222 \nb3=u@host.example:22\n")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]machine{
		"builder-1": {user: "dy", addr: "10.0.0.5:22"},
		"b2":        {user: "ci", addr: "[::1]:2222"},
		"b3":        {user: "u", addr: "host.example:22"},
	}
	for name, m := range want {
		if got[name] != m {
			t.Errorf("machine %s = %+v, want %+v", name, got[name], m)
		}
	}
	if len(got) != len(want) {
		t.Errorf("read %d machines, want %d: %+v", len(got), len(want), got)
	}
}

func TestParseMachinesRefusesWhatNamesNoMachine(t *testing.T) {
	for _, s := range []string{"", "# only a comment", "builder-1", "builder-1=10.0.0.5",
		"=dy@10.0.0.5", "a=dy@h\na=dy@h2", "a=@h", "a=dy@",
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
	good := map[string]string{"machines": "m=dy@127.0.0.1:2222", "key": key, "known_hosts": hosts}
	if _, err := configure(good, file); err != nil {
		t.Fatalf("configure = %v", err)
	}
	for need, bad := range map[string]string{"key": "not a key", "known_hosts": " \n", "machines": ""} {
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
	if pid == "" || strings.Trim(pid, "0123456789") != "" {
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
