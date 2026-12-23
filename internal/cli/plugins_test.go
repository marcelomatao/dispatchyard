package cli

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A plugins file that approves a plugin with no signature stops the
// server as a usage error before anything opens, in either mode, and
// names the plugin.
func TestRunServerRefusesAnUnsignedPlugin(t *testing.T) {
	dir := t.TempDir()
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	program := filepath.Join(dir, "slack")
	for name, body := range map[string]string{
		"slack":               "#!/bin/sh\n",
		"slack.manifest.json": `{"name":"slack","kind":"notifier","version":"1","needs":[]}`,
		"plugins.json": `{"publishers":[{"name":"us","key":"` + base64.StdEncoding.EncodeToString(pub) + `"}],` +
			`"plugins":[{"name":"slack","publisher":"us","program":"` + program + `","grants":{}}]}`,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	file := filepath.Join(dir, "plugins.json")
	local := filepath.Join(dir, "local.json")
	if err := os.WriteFile(local, []byte(`{"mode": "local", "data_dir": "`+filepath.Join(dir, "data")+
		`", "plugins_file": "`+file+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cluster := clusterSettings(t, "https://127.0.0.1:1")
	b, err := os.ReadFile(cluster)
	if err != nil {
		t.Fatal(err)
	}
	b = bytes.Replace(b, []byte(`"mode": "cluster",`), []byte(`"mode": "cluster", "plugins_file": "`+file+`",`), 1)
	if err := os.WriteFile(cluster, b, 0o600); err != nil {
		t.Fatal(err)
	}
	for name, path := range map[string]string{"local": local, "cluster": cluster} {
		t.Run(name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			if code := Run(t.Context(), []string{"server", "--config", path}, "dev", &stdout, &stderr); code != 2 {
				t.Errorf("exit %d, want 2:\n%s", code, stderr.String())
			}
			if !strings.Contains(stderr.String(), `"slack" has no signature`) || strings.Contains(stderr.String(), `"msg":"listening"`) {
				t.Errorf("stderr does not name the unsigned plugin, or the server listened:\n%s", stderr.String())
			}
		})
	}
	if _, err := os.Stat(filepath.Join(dir, "data")); !os.IsNotExist(err) {
		t.Errorf("the local server made its data dir before refusing the plugin: %v", err)
	}
}
