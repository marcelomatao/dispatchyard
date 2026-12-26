package cli

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/marcelomatao/dispatchyard/internal/config"
	"github.com/marcelomatao/dispatchyard/internal/plugins"
	"github.com/marcelomatao/dispatchyard/internal/plugins/sandbox"
)

// pluginRun runs dispatchyard with args and returns its exit code and
// output.
func pluginRun(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := Run(t.Context(), args, "dev", &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

// A publisher makes a key, signs a plugin with it, and an admin checks the
// plugin against the public key, as the broker will.
func TestPluginsKeygenSignVerify(t *testing.T) {
	dir := t.TempDir()
	key := filepath.Join(dir, "acme.key")
	code, out, errOut := pluginRun(t, "plugins", "keygen", "--out", key)
	if code != 0 {
		t.Fatalf("keygen: exit %d: %s", code, errOut)
	}
	pub := filepath.Join(dir, "acme.pub")
	for _, want := range []string{pub, "sha256:", `"name": "acme"`} {
		if !strings.Contains(out, want) {
			t.Errorf("keygen output lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "PRIVATE") {
		t.Errorf("keygen printed the private key:\n%s", out)
	}
	program := filepath.Join(dir, "slack")
	writePluginFile(t, program, "a program")
	writePluginFile(t, program+".manifest.json",
		`{"name":"slack","kind":"notifier","version":"1.0.0","needs":[{"name":"token","kind":"secret","why":"to post"},`+
			`{"name":"color","kind":"setting","optional":true,"why":"of a post; blue by default"}]}`)
	if code, out, errOut = pluginRun(t, "plugins", "sign", "--key", key, program); code != 0 {
		t.Fatalf("sign: exit %d: %s", code, errOut)
	}
	if !strings.Contains(out, "signed slack 1.0.0 (notifier)") {
		t.Errorf("sign output:\n%s", out)
	}
	if code, out, errOut = pluginRun(t, "plugins", "verify", "--publisher-key", pub, program); code != 0 {
		t.Fatalf("verify: exit %d: %s", code, errOut)
	}
	if !strings.Contains(out, "token, a secret: to post") || !strings.Contains(out, "color, an optional setting: of a post") {
		t.Errorf("verify does not list the needs:\n%s", out)
	}
	// A changed program no longer verifies.
	writePluginFile(t, program, "another program")
	if code, _, errOut = pluginRun(t, "plugins", "verify", "--publisher-key", pub, program); code != 1 ||
		!strings.Contains(errOut, "not signed by a trusted publisher") {
		t.Errorf("verify of a changed program: exit %d: %s", code, errOut)
	}
}

// sign takes the manifest and writes the signature where it is told, as
// the release does.
func TestPluginsSignTakesItsFilesWhereItIsTold(t *testing.T) {
	dir := t.TempDir()
	key := filepath.Join(dir, "acme.key")
	if code, _, errOut := pluginRun(t, "plugins", "keygen", "--out", key); code != 0 {
		t.Fatal(errOut)
	}
	program := filepath.Join(dir, "bin", "slack")
	if err := os.MkdirAll(filepath.Dir(program), 0o750); err != nil {
		t.Fatal(err)
	}
	writePluginFile(t, program, "a program")
	manifest := filepath.Join(dir, "manifest.json")
	writePluginFile(t, manifest, `{"name":"slack","kind":"notifier","version":"1","needs":[]}`)
	sig := filepath.Join(dir, "sigs", "slack.sig")
	if err := os.MkdirAll(filepath.Dir(sig), 0o750); err != nil {
		t.Fatal(err)
	}
	if code, _, errOut := pluginRun(t, "plugins", "sign", "--key", key, "--manifest", manifest, "--out", sig, program); code != 0 {
		t.Fatalf("sign: exit %d: %s", code, errOut)
	}
	if _, err := os.Stat(sig); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(program + ".sig"); err == nil {
		t.Error("sign wrote PROGRAM.sig too")
	}
}

func TestPluginsUsageErrors(t *testing.T) {
	dir := t.TempDir()
	key := filepath.Join(dir, "acme.key")
	if code, _, errOut := pluginRun(t, "plugins", "keygen", "--out", key); code != 0 {
		t.Fatal(errOut)
	}
	openKey := filepath.Join(dir, "open.key")
	if code, _, errOut := pluginRun(t, "plugins", "keygen", "--out", openKey); code != 0 {
		t.Fatal(errOut)
	}
	if err := os.Chmod(openKey, 0o644); err != nil {
		t.Fatal(err)
	}
	program := filepath.Join(dir, "slack")
	writePluginFile(t, program, "a program")
	writePluginFile(t, program+".manifest.json", `{"name":"Slack!","kind":"notifier","version":"1"}`)
	unsigned := filepath.Join(dir, "unsigned")
	writePluginFile(t, unsigned, "a program")
	writePluginFile(t, unsigned+".manifest.json", `{"name":"unsigned","kind":"notifier","version":"1","needs":[]}`)
	for _, c := range []struct {
		name string
		args []string
		code int
		says string
	}{
		{"no subcommand", []string{"plugins"}, 2, "usage"},
		{"keygen without --out", []string{"plugins", "keygen"}, 2, "--out"},
		{"keygen not NAME.key", []string{"plugins", "keygen", "--out", filepath.Join(dir, "x.pem")}, 2, "NAME.key"},
		{"keygen over a key", []string{"plugins", "keygen", "--out", key}, 1, "not replaced"},
		{"sign without --key", []string{"plugins", "sign", program}, 2, "--key"},
		{"sign without a program", []string{"plugins", "sign", "--key", key}, 2, "want 1 argument"},
		{"sign with an open key", []string{"plugins", "sign", "--key", openKey, program}, 1, "chmod 600"},
		{"sign a bad manifest", []string{"plugins", "sign", "--key", key, program}, 1, "manifest"},
		{"verify without a key", []string{"plugins", "verify", program}, 2, "--publisher-key"},
		{"verify with no signature", []string{"plugins", "verify", "--publisher-key", filepath.Join(dir, "acme.pub"), unsigned}, 1,
			"not signed by a trusted publisher"},
	} {
		code, _, errOut := pluginRun(t, c.args...)
		if code != c.code || !strings.Contains(errOut, c.says) {
			t.Errorf("%s: exit %d, want %d, saying %q:\n%s", c.name, code, c.code, c.says, errOut)
		}
	}
}

func writePluginFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// plugins sandbox refuses rules it cannot read, and a program it cannot
// become, without running anything.
func TestPluginsSandboxUsageErrors(t *testing.T) {
	if code, _, errOut := pluginRun(t, "plugins", "sandbox", "--dir", "relative", "--", "/bin/true"); code != 2 ||
		!strings.Contains(errOut, "clean absolute path") {
		t.Errorf("a relative directory: exit %d: %s", code, errOut)
	}
	if code, _, errOut := pluginRun(t, "plugins", "sandbox", "--dir", t.TempDir()); code != 2 ||
		!strings.Contains(errOut, "no program") {
		t.Errorf("no program: exit %d: %s", code, errOut)
	}
}

// A broker with plugins sandboxes them with its own program, unless its
// settings say none.
func TestPlacePlugins(t *testing.T) {
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "plugins.json")
	if err := os.WriteFile(file, []byte(`{"publishers":[{"name":"us","key":"`+plugins.PublicKeyText(pub)+`"}],`+
		`"plugins":[{"name":"slack","publisher":"us","program":"/usr/lib/dy/slack"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	s := config.Settings{PluginsFile: file, PluginsDir: "/var/lib/dy/plugins"}
	at, err := placePlugins(s)
	switch {
	case sandbox.ABI() < 1:
		if err == nil || !strings.Contains(err.Error(), "plugins_sandbox") {
			t.Errorf("no Landlock: %v, want a refusal naming plugins_sandbox", err)
		}
	case err != nil || len(at.sandbox) != 3 || at.sandbox[1] != "plugins" || at.sandbox[2] != "sandbox":
		t.Errorf("placePlugins = %+v, %v", at, err)
	}
	s.PluginsSandbox = config.SandboxNone
	if at, err := placePlugins(s); err != nil || at.sandbox != nil || at.file != s.PluginsFile || at.dir != s.PluginsDir {
		t.Errorf("none: %+v, %v", at, err)
	}
	if at, err := placePlugins(config.Settings{}); err != nil || at.sandbox != nil {
		t.Errorf("no plugins: %+v, %v", at, err)
	}
}
