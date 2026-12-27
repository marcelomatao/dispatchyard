//go:build integration && linux

package sshrunner

import (
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/types/known/durationpb"

	runnerv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/plugin/runner/v1"
	"github.com/marcelomatao/dispatchyard/internal/plugins"
	"github.com/marcelomatao/dispatchyard/internal/plugins/plugintest"
	"github.com/marcelomatao/dispatchyard/sdk/go/plugin/contract"
)

// systemdTestEnv is set where this user's own systemd manager runs and
// lingers, as CI's runners job makes it; elsewhere the test skips.
const systemdTestEnv = "DISPATCHYARD_TEST_SYSTEMD_USER"

// A real OpenSSH server to log in to as this user, as CI's runners job
// sets one up: where (user@host:port), the private key's file and the
// granted known_hosts lines' file. Without them the test's own small
// server stands in.
const (
	sshTargetEnv     = "DISPATCHYARD_TEST_SSH_TARGET"
	sshKeyEnv        = "DISPATCHYARD_TEST_SSH_KEY_FILE"
	sshKnownHostsEnv = "DISPATCHYARD_TEST_SSH_KNOWN_HOSTS_FILE"
)

// machineGrants are the runner's grants for builder-1: the real OpenSSH
// server the environment names, or else the test's own.
func machineGrants(t *testing.T) map[string]string {
	t.Helper()
	target := os.Getenv(sshTargetEnv)
	if target == "" {
		signer, key := testKey(t)
		return startSSHD(t, signer.PublicKey()).grants("builder-1", key)
	}
	read := func(env string) string {
		b, err := os.ReadFile(os.Getenv(env)) //nolint:gosec // the test's own files, named by CI
		if err != nil {
			t.Fatalf("%s: %v", env, err)
		}
		return string(b)
	}
	return map[string]string{"machines": "builder-1=" + target, "key": read(sshKeyEnv),
		"known_hosts": read(sshKnownHostsEnv), "ssh": target, "step_keys": "none"}
}

// hogCap is the test step's memory cap.
const hogCap = 64 << 20

// TestRunnerMemoryHogHelper is a step that tries to use eight times its
// cap; it does nothing in a plain test run.
func TestRunnerMemoryHogHelper(t *testing.T) {
	if os.Getenv("DY_MEMORY_HOG") != "1" {
		return
	}
	var held [][]byte
	for i := 1; i <= 128; i++ {
		b := make([]byte, 4<<20)
		for j := range b {
			b[j] = byte(j)
		}
		held = append(held, b)
		fmt.Printf("allocated %d MiB\n", 4*i)
	}
	fmt.Println("allocated all", len(held))
	time.Sleep(time.Hour)
}

// The plugin, run by the plugin host, passes the contract every runner
// must pass, and logs in to a machine over ssh, a
// real OpenSSH server in CI, and runs a step in a scope of the login user's real systemd manager: the
// step tries to use eight times its cap and is held at the cap, a stop
// ends it, and its scope is gone afterwards.
func TestIntegrationSSHRunnerHoldsAStepAtItsCap(t *testing.T) {
	if os.Getenv(systemdTestEnv) == "" {
		t.Skip(systemdTestEnv + " is not set: no lingering systemd manager of this user to make scopes in")
	}
	_, a := plugintest.Install(t, "github.com/marcelomatao/dispatchyard/cmd/dispatchyard-ssh-runner",
		"dispatchyard-ssh-runner", Manifest, machineGrants(t))
	plugin := plugintest.Start(t, a)
	client := runnerv1.NewRunnerClient(plugin.Conn)
	t.Run("contract", func(t *testing.T) { contract.Runner(t, plugin.Conn, "builder-1") })
	t.Run("a signature counts once for two brokers", func(t *testing.T) {
		pub, key, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		a.Plugins[0].Grants["step_keys"] = "acme=" + plugins.PublicKeyText(pub)
		first := plugintest.Start(t, a).Conn
		contract.SignedOnly(t, first, "acme", "builder-1", key)
		contract.SignedOnce(t, first, plugintest.Start(t, a).Conn, "acme", "builder-1", key)
	})

	const lease = "lse_INTEGRATION1"
	unit := "dy-" + lease + ".scope"
	stream, err := client.Run(t.Context(), &runnerv1.RunRequest{LeaseId: lease, Machine: "builder-1",
		Argv: []string{"env", "DY_MEMORY_HOG=1", os.Args[0], "-test.run=^TestRunnerMemoryHogHelper$"},
		Caps: &runnerv1.Caps{MemoryHighBytes: hogCap}})
	if err != nil {
		t.Fatal(err)
	}
	e, err := stream.Recv()
	if err != nil || e.GetStarted().GetUnit() != unit {
		t.Fatalf("first event %v, %v; want started in %s", e, err, unit)
	}
	events := make(chan *runnerv1.RunEvent, 1024)
	go func() {
		defer close(events)
		for {
			e, err := stream.Recv()
			if err != nil {
				if !errors.Is(err, io.EOF) {
					t.Errorf("the stream: %v", err)
				}
				return
			}
			events <- e
		}
	}()

	cgroup := filepath.Join("/sys/fs/cgroup", systemctl(t, "show", "-p", "ControlGroup", "--value", unit))
	most := mostMemory(cgroup, 8*time.Second)
	if most == 0 || most > hogCap+hogCap/4 {
		t.Errorf("the step's scope held %d bytes, want about %d at most", most, hogCap)
	}
	b, _ := os.ReadFile(filepath.Join(cgroup, "memory.events")) //nolint:gosec // the step's scope
	if !strings.Contains(string(b), "high ") || strings.Contains(string(b), "high 0\n") {
		t.Errorf("the scope never held the step at memory.high: %s", b)
	}

	if _, err := client.Stop(t.Context(), &runnerv1.StopRequest{LeaseId: lease, Grace: durationpb.New(time.Second)}); err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	var exited *runnerv1.Exited
	for e := range events {
		out.Write(e.GetOutput().GetData())
		if e.GetExited() != nil {
			exited = e.GetExited()
		}
	}
	if exited.GetSignal() != "TERM" || exited.GetPeakMemoryBytes() == 0 || exited.GetPeakMemoryBytes() > hogCap+hogCap/4 {
		t.Errorf("exited %v, want ended by TERM with a peak of about %d at most", exited, hogCap)
	}
	if !strings.Contains(out.String(), "allocated 4 MiB") {
		t.Errorf("the step's output never streamed: %q", out.String())
	}
	if state := systemctl(t, "show", "-p", "ActiveState", "--value", unit); state == "active" {
		t.Errorf("the step's scope is still %s after it ended", state)
	}
}

// systemctl asks this user's manager, for the test's own checks.
func systemctl(t *testing.T, args ...string) string {
	t.Helper()
	out, err := exec.CommandContext(t.Context(), "systemctl", append([]string{"--user"}, args...)...).Output() //nolint:gosec // the test's own arguments
	if err != nil {
		t.Fatalf("systemctl --user %v: %v", args, err)
	}
	return strings.TrimSpace(string(out))
}

// mostMemory is the most memory cgroup held over d.
func mostMemory(cgroup string, d time.Duration) uint64 {
	var most uint64
	for deadline := time.Now().Add(d); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		b, err := os.ReadFile(filepath.Join(cgroup, "memory.current")) //nolint:gosec // the step's scope
		if err == nil {
			n, _ := strconv.ParseUint(strings.TrimSpace(string(b)), 10, 64)
			most = max(most, n)
		}
	}
	return most
}
