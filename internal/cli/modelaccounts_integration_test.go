//go:build integration && linux

package cli

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	modelaccountv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/plugin/modelaccount/v1"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/plugins/modelaccount"
	"github.com/marcelomatao/dispatchyard/internal/plugins/modelaccount/fakes"
	"github.com/marcelomatao/dispatchyard/internal/plugins/plugintest"
	"github.com/marcelomatao/dispatchyard/internal/resource"
	"github.com/marcelomatao/dispatchyard/internal/server"
)

// The model-account plugin that the settings name calls a model at each
// provider with a key from the vault, which the broker never holds.
func TestIntegrationTheBrokerCallsModelsThroughThePlugin(t *testing.T) {
	f := fakes.New(t)
	file, _ := plugintest.Install(t, "github.com/marcelomatao/dispatchyard/cmd/dispatchyard-model-accounts",
		"dispatchyard-model-accounts", modelaccount.Manifest, f.Grants())
	at := pluginPlace{file: file, dir: plugintest.Dir(t), sandbox: testSandbox()}
	var sessions server.AgentSessions
	stop, err := openModelAccounts(t.Context(), at, "model-accounts", &sessions, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	for account, model := range map[string]string{"claude": "claude-small", "gpt": "gpt-small", "router": "acme/small"} {
		out, err := sessions.ModelAccounts.Complete(t.Context(), &modelaccountv1.CompleteRequest{Customer: "acme", Account: account,
			Model: model, Input: "?", Schema: `{"type":"object"}`, MaxOutputTokens: 100})
		if err != nil || out.GetText() != `{"ok":true}` {
			t.Errorf("%s: %v, %v", account, out, err)
		}
		if err != nil && strings.Contains(err.Error(), "key-") {
			t.Errorf("%s: the error shows a key: %v", account, err)
		}
	}
	if none, err := openModelAccounts(t.Context(), at, "", &sessions, nil); err != nil {
		t.Errorf("no plugin: %v", err)
	} else {
		none()
	}
}

// A running broker records the accounts' quotas in each customer's log.
func TestIntegrationABrokerRecordsItsAccountsQuotas(t *testing.T) {
	f := fakes.New(t)
	file, _ := plugintest.Install(t, "github.com/marcelomatao/dispatchyard/cmd/dispatchyard-model-accounts",
		"dispatchyard-model-accounts", modelaccount.Manifest, f.Grants())
	store, err := openLocalLog(t.Context(), filepath.Join(t.TempDir(), "data"))
	if err != nil {
		t.Fatal(err)
	}
	sessions := server.AgentSessions{Store: store}
	stop, err := openModelAccounts(t.Context(), pluginPlace{file: file, dir: plugintest.Dir(t), sandbox: testSandbox()},
		"model-accounts", &sessions, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stop)
	b := startTestCluster(t, sessions)
	closeAfter(t, b, func() { _ = store.Close() })
	resources := resource.NewService(store, nil)
	var last []resource.AccountRoom
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if err := resources.Read(t.Context(), eventlog.CustomerID("acme"), func(v *resource.View) { last = v.Accounts() }); err != nil {
			t.Fatal(err)
		}
		if len(last) > 0 {
			break
		}
	}
	if len(last) != 1 || last[0].Name != "router" || last[0].Quotas[0].Limit != 2000 || last[0].Quotas[0].Used != 450 {
		t.Errorf("the log has the accounts %+v, want router with its spending limit", last)
	}
}
