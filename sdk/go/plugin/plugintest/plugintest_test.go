//go:build linux

package plugintest_test

import (
	"testing"

	"github.com/marcelomatao/dispatchyard/internal/plugins/kuberunner"
	"github.com/marcelomatao/dispatchyard/internal/plugins/sshrunner"
	"github.com/marcelomatao/dispatchyard/sdk/go/plugin/contract"
	"github.com/marcelomatao/dispatchyard/sdk/go/plugin/plugintest"
)

// The project's own runners run no step before they have their grants.
func TestRunnersBeforeConfigure(t *testing.T) {
	for program, manifest := range map[string][]byte{
		"dispatchyard-ssh-runner":        sshrunner.Manifest,
		"dispatchyard-kubernetes-runner": kuberunner.Manifest,
	} {
		t.Run(program, func(t *testing.T) {
			contract.RunnerUnconfigured(t, plugintest.StartUnconfigured(t, plugintest.Plugin{
				Package: "github.com/marcelomatao/dispatchyard/cmd/" + program, Manifest: manifest}))
		})
	}
}
