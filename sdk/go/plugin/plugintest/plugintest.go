// Package plugintest starts a plugin as the broker does, for the plugin's
// own tests: signed with a key made for the test, approved with the grants
// the test gives, and called through its socket. The plugin may be written
// in any language.
package plugintest

import (
	"os"
	"path/filepath"
	"testing"

	"google.golang.org/grpc"

	"github.com/marcelomatao/dispatchyard/internal/plugins"
	internal "github.com/marcelomatao/dispatchyard/internal/plugins/plugintest"
)

// Plugin is the plugin to start.
type Plugin struct {
	// Package is the Go package of its program, such as ".", which Start
	// builds; or Program the path of a program built already.
	Package, Program string
	// Manifest is what its PROGRAM.manifest.json holds.
	Manifest []byte
	// Grants are what an admin would grant, by need. A secret's is its
	// value: Start writes it to a file as an admin does.
	Grants map[string]string
}

// Start starts p and returns the connection the broker would call it on. The
// plugin is stopped when t ends. It runs with no sandbox, unlike under a
// broker, so test the network grant of a plugin with a broker too. Linux
// only, as plugins are.
func Start(t *testing.T, p Plugin) grpc.ClientConnInterface {
	t.Helper()
	return internal.Start(t, approve(t, p)).Conn
}

// StartUnconfigured is Start for a plugin that is not handed its grants, to
// test that it refuses its kind's calls until it is.
func StartUnconfigured(t *testing.T, p Plugin) grpc.ClientConnInterface {
	t.Helper()
	return internal.StartUnconfigured(t, approve(t, p))
}

func approve(t *testing.T, p Plugin) plugins.Approvals {
	t.Helper()
	if (p.Package == "") == (p.Program == "") {
		t.Fatal("plugintest: give the plugin's Package or its Program")
	}
	if p.Package != "" {
		_, a := internal.Install(t, p.Package, "plugin", p.Manifest, p.Grants)
		return a
	}
	// A copy, so that nothing is written beside the caller's program.
	b, err := os.ReadFile(p.Program)
	if err != nil {
		t.Fatal(err)
	}
	program := filepath.Join(t.TempDir(), filepath.Base(p.Program))
	if err := os.WriteFile(program, b, 0o700); err != nil { //nolint:gosec // a program to run
		t.Fatal(err)
	}
	_, a := internal.Approve(t, program, p.Manifest, p.Grants)
	return a
}
