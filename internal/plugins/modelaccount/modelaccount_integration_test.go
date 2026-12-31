//go:build integration && linux

package modelaccount_test

import (
	"testing"

	"github.com/marcelomatao/dispatchyard/internal/plugins/contract"
	"github.com/marcelomatao/dispatchyard/internal/plugins/modelaccount"
	"github.com/marcelomatao/dispatchyard/internal/plugins/modelaccount/fakes"
	"github.com/marcelomatao/dispatchyard/internal/plugins/plugintest"
)

// The built plugin, started by the plugin host in its sandbox, passes the
// contract with an account at each provider, and ends the key it was given
// when it stops.
func TestIntegrationThePluginPassesTheContractAtEachProvider(t *testing.T) {
	f := fakes.New(t)
	_, a := plugintest.Install(t, "github.com/marcelomatao/dispatchyard/cmd/dispatchyard-model-accounts",
		modelaccount.Name, modelaccount.Manifest, f.Grants())
	p := plugintest.Start(t, a)
	for account, model := range map[string]string{"claude": "claude-small", "gpt": "gpt-small", "router": "acme/small"} {
		t.Run(account, func(t *testing.T) { contract.ModelAccount(t, p.Conn, account, model) })
	}
	if err := p.Stop(); err != nil {
		t.Errorf("Stop: %v", err)
	}
	if issued, revoked := f.Keys(); len(issued) != 1 || len(revoked) != 1 {
		t.Errorf("made %v and ended %v", issued, revoked)
	}
}
