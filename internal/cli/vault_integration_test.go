//go:build integration && linux

package cli

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"testing"

	"github.com/marcelomatao/dispatchyard/internal/blocker/answer"
	"github.com/marcelomatao/dispatchyard/internal/config"
	"github.com/marcelomatao/dispatchyard/internal/plugins/openbao/baotest"
	"github.com/marcelomatao/dispatchyard/internal/sealing"
)

// A cluster broker whose settings hold neither its answer key nor its
// database password takes both from the vault plugin, and the plugin
// stops with the broker.
func TestIntegrationTheBrokerTakesItsSecretsFromTheVault(t *testing.T) {
	schema, app, ownerDSN, appDSN := emptySchema(t)
	if code, out := migrate(t, schema, app, ownerDSN); code != 0 {
		t.Fatalf("migrate: exit %d:\n%s", code, out)
	}
	seed := make([]byte, ed25519.SeedSize)
	if _, err := rand.Read(seed); err != nil {
		t.Fatal(err)
	}
	want, err := answer.NewSigner(seed)
	if err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(appDSN)
	if err != nil {
		t.Fatal(err)
	}
	pass, _ := u.User.Password()
	u.User = url.User(u.User.Username())
	o := baotest.New(t, map[string]string{
		"answer_key":        base64.StdEncoding.EncodeToString(seed),
		"postgres_password": pass,
	})
	pluginsFile, _ := o.Install(t)
	dir := t.TempDir()
	if _, err := sealing.GenerateMasterKey(filepath.Join(dir, "master.key")); err != nil {
		t.Fatal(err)
	}
	s := config.Settings{
		Mode: config.ModeCluster, PostgresDSN: u.String(), PostgresSchema: schema,
		MasterKeyFile: filepath.Join(dir, "master.key"), KeysDir: filepath.Join(dir, "keys"),
		PluginsFile: pluginsFile, PluginsDir: baotest.PluginsDir(t), VaultPlugin: "openbao",
	}
	vault, err := openVault(t.Context(), s, pluginPlace{file: s.PluginsFile, dir: s.PluginsDir, sandbox: testSandbox()},
		slog.New(slog.NewTextHandler(os.Stderr, nil)))
	if err != nil {
		t.Fatal(err)
	}
	sessions, _, closeSessions, err := openClusterSessions(t.Context(), s, vault)
	if err != nil {
		vault.close()
		t.Fatal(err)
	}
	if got := sessions.Signer.KeyID(); got != want.KeyID() {
		t.Errorf("answers are signed with key %s, want the vault's %s", got, want.KeyID())
	}
	closeSessions()
	vault.close()
	select {
	case <-vault.plugin.Exited():
	default:
		t.Error("the vault plugin still runs")
	}

	// Without the password in the vault, the broker cannot connect.
	s.PostgresDSN = u.String()
	o2 := baotest.New(t, map[string]string{"answer_key": base64.StdEncoding.EncodeToString(seed)})
	s.PluginsFile, _ = o2.Install(t)
	vault, err = openVault(t.Context(), s, pluginPlace{file: s.PluginsFile, dir: s.PluginsDir, sandbox: testSandbox()},
		slog.New(slog.NewTextHandler(os.Stderr, nil)))
	if err != nil {
		t.Fatal(err)
	}
	defer vault.close()
	if _, _, _, err := openClusterSessions(t.Context(), s, vault); err == nil {
		t.Error("the broker opened its log with no database password")
	}
}
