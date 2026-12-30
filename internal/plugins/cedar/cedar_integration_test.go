//go:build integration && linux

package cedar_test

import (
	"testing"

	"github.com/marcelomatao/dispatchyard/internal/plugins/cedar"
	"github.com/marcelomatao/dispatchyard/internal/plugins/plugintest"
	"github.com/marcelomatao/dispatchyard/sdk/go/plugin/contract"
)

// The program, in the sandbox the broker runs it in, keeps the policy protocol's promises.
func TestIntegrationTheCedarPluginKeepsThePolicyProtocol(t *testing.T) {
	_, approved := plugintest.Install(t, "github.com/marcelomatao/dispatchyard/cmd/dispatchyard-cedar", "dispatchyard-cedar", cedar.Manifest, nil)
	contract.Policy(t, plugintest.StartSandboxed(t, approved, "../../..").Conn, contract.PolicyTexts{
		OnlyBuildBot: `permit(principal == Agent::"build-bot", action, resource == Option::"retry") when { context.kind == "retry-flaky-test" };`,
		Both:         `permit(principal, action, resource);`,
		Broken:       `permit(principal`,
	})
}
