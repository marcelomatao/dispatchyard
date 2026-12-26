// Package plugintest builds a plugin's program, signs it with its manifest
// and approves it, for the integration tests of plugins and of the broker.
package plugintest

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/marcelomatao/dispatchyard/internal/plugins"
)

// Install builds the Go package pkg into a new folder as the plugin name,
// signs it with manifest, and approves it with grants, a secret's grant
// being its value, which Install writes to a file only its owner reads.
// It returns the plugins file it wrote there, and its approvals.
func Install(t *testing.T, pkg, name string, manifest []byte, grants map[string]string) (string, plugins.Approvals) {
	t.Helper()
	program := filepath.Join(t.TempDir(), name)
	build := exec.CommandContext(t.Context(), "go", "build", "-o", program, pkg) //nolint:gosec // into the test's own folder
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build %s: %v\n%s", pkg, err, out)
	}
	return Approve(t, program, manifest, grants)
}

// Approve is Install for a program built already, beside which it writes the
// manifest, the signature and the secrets.
func Approve(t *testing.T, program string, manifest []byte, grants map[string]string) (string, plugins.Approvals) {
	t.Helper()
	m, err := plugins.ParseManifest(manifest)
	if err != nil {
		t.Fatal(err)
	}
	dir, name := filepath.Split(program)
	bin, err := os.ReadFile(program) //nolint:gosec // built just now
	if err != nil {
		t.Fatal(err)
	}
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	write := func(file string, body []byte, mode os.FileMode) string {
		p := filepath.Join(dir, file)
		if err := os.WriteFile(p, body, mode); err != nil { //nolint:gosec // the test's own folder
			t.Fatal(err)
		}
		return p
	}
	write(name+".manifest.json", manifest, 0o644)
	write(name+".sig", []byte(plugins.Sign(priv, bin, manifest)), 0o644)
	given := map[string]string{}
	for k, v := range grants {
		given[k] = v
	}
	for _, n := range m.Needs {
		if v, ok := given[n.Name]; ok && n.Kind == "secret" {
			given[n.Name] = write("secret-"+n.Name, []byte(v), 0o600)
		}
	}
	a := plugins.Approvals{
		Publishers: []plugins.Publisher{{Name: "us", Key: base64.StdEncoding.EncodeToString(pub)}},
		Plugins:    []plugins.Approval{{Name: m.Name, Publisher: "us", Program: program, Grants: given}},
	}
	b, err := json.Marshal(a)
	if err != nil {
		t.Fatal(err)
	}
	return write("plugins.json", b, 0o600), a
}

// Dir returns a short folder for plugins, since a unix socket's path is
// short, removed when t ends.
func Dir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "dyp")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

// Start starts the approved plugin a approves, through the plugin host,
// and stops it when t ends.
func Start(t *testing.T, a plugins.Approvals) *plugins.Plugin {
	t.Helper()
	h := &plugins.Host{Dir: Dir(t), Approvals: a, Logger: slog.New(slog.NewTextHandler(os.Stderr, nil))}
	p, err := h.Start(t.Context(), a.Plugins[0].Name)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Stop() })
	return p
}
