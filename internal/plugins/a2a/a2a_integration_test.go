//go:build integration && linux

package a2a_test

import (
	"net/http/httptest"
	"testing"

	"github.com/marcelomatao/dispatchyard/internal/plugins/a2a"
	"github.com/marcelomatao/dispatchyard/internal/plugins/a2a/fakes"
	"github.com/marcelomatao/dispatchyard/internal/plugins/plugintest"
	"github.com/marcelomatao/dispatchyard/sdk/go/plugin/contract"
)

// The program, run by the plugin host, keeps the agent protocol's promises
// over both of A2A's bindings.
func TestIntegrationTheA2APluginKeepsTheAgentProtocol(t *testing.T) {
	for binding, scheme := range map[string]string{"HTTP+JSON": "", "JSON-RPC": "jsonrpc+"} {
		t.Run(binding, func(t *testing.T) {
			agent := &fakes.Agent{Token: "tok-1"}
			srv := httptest.NewServer(agent)
			t.Cleanup(srv.Close)
			_, approved := plugintest.Install(t, "github.com/marcelomatao/dispatchyard/cmd/dispatchyard-a2a", "dispatchyard-a2a", a2a.Manifest,
				map[string]string{"agents": "acme/planner=" + scheme + srv.URL, "tokens": "acme/planner=tok-1", "servers": srv.Listener.Addr().String()})
			contract.AgentProtocol(t, plugintest.Start(t, approved).Conn, contract.WaitingAgent{
				Customer: "acme", Name: "planner",
				Ask: func(question string) { agent.Ask(map[string]any{"text": question}) },
				Got: func() []string {
					var out []string
					for _, m := range agent.Sent() {
						out = append(out, m.Text)
					}
					return out
				},
			})
		})
	}
}
