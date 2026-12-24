//go:build integration && linux

package cli

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"log/slog"
	"os"
	"testing"

	"golang.org/x/crypto/ssh"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	runnerv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/plugin/runner/v1"
	"github.com/marcelomatao/dispatchyard/internal/config"
	"github.com/marcelomatao/dispatchyard/internal/plugins/plugintest"
	"github.com/marcelomatao/dispatchyard/internal/plugins/sshrunner"
	"github.com/marcelomatao/dispatchyard/internal/steprun"
)

// The broker starts each runner plugin its settings name once, however
// many machines it runs steps on, and refuses one the plugins file does
// not approve.
func TestIntegrationTheBrokerStartsEachRunnerOnce(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	block, err := ssh.MarshalPrivateKey(priv, "")
	if err != nil {
		t.Fatal(err)
	}
	host, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	file, _ := plugintest.Install(t, "github.com/marcelomatao/dispatchyard/cmd/dispatchyard-ssh-runner", "ssh",
		sshrunner.Manifest, map[string]string{
			"machines":    "builder-1=dy@192.0.2.5\nbuilder-2=dy@192.0.2.6",
			"step_keys":   "none",
			"known_hosts": "192.0.2.5 " + string(ssh.MarshalAuthorizedKey(host)) + "192.0.2.6 " + string(ssh.MarshalAuthorizedKey(host)),
			"key":         string(pem.EncodeToMemory(block)),
			"ssh":         "192.0.2.5:22, 192.0.2.6:22",
		})
	log := slog.New(slog.NewTextHandler(os.Stderr, nil))
	runners, stop, err := openRunners(t.Context(), pluginPlace{file: file, dir: plugintest.Dir(t), sandbox: testSandbox()}, map[config.RunnerMachine]string{{Customer: "acme", Machine: "builder-1"}: "ssh", {Customer: "acme", Machine: "builder-2"}: "ssh"}, log)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	if len(runners) != 2 || runners[steprun.Machine{Customer: "acme", Name: "builder-1"}].Name != "ssh" ||
		runners[steprun.Machine{Customer: "acme", Name: "builder-2"}].Name != "ssh" {
		t.Errorf("runners %v", runners)
	}
	for m, r := range runners {
		if _, err := r.Client.Stop(t.Context(), &runnerv1.StopRequest{LeaseId: "lse_NONE"}); status.Code(err) != codes.NotFound {
			t.Errorf("%s's runner: Stop = %v, want NotFound from the plugin", m, err)
		}
	}
	if _, _, err := openRunners(t.Context(), pluginPlace{file: file, dir: plugintest.Dir(t), sandbox: testSandbox()}, map[config.RunnerMachine]string{{Customer: "acme", Machine: "builder-1"}: "kube"}, log); err == nil {
		t.Error("a runner the plugins file does not approve started")
	}
}
