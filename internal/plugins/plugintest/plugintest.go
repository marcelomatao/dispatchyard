// Package plugintest builds a plugin's program, signs it with its manifest
// and approves it, for the integration tests of plugins and of the broker.
package plugintest

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"

	"github.com/marcelomatao/dispatchyard/internal/plugins"
	"github.com/marcelomatao/dispatchyard/internal/plugins/sandbox"
)

// Install builds the Go package pkg into a new folder as the plugin name,
// signs it with manifest, and approves it with grants, a secret's grant
// being its value, which Install writes to a file only its owner reads.
// It returns the plugins file it wrote there, and its approvals.
func Install(t *testing.T, pkg, name string, manifest []byte, grants map[string]string) (string, plugins.Approvals) {
	t.Helper()
	program := filepath.Join(t.TempDir(), name)
	build := exec.CommandContext(t.Context(), "go", "build", "-o", program, pkg) //nolint:gosec // into the test's own folder
	// As the release builds it. With cgo each thread takes 8 MiB, and many
	// threads then take a call's process over its limit.
	build.Env = append(os.Environ(), "CGO_ENABLED=0")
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
	return start(t, a, nil)
}

// StartSandboxed is Start with the plugin in the sandbox that the broker,
// built from the repository at root, runs it in. It skips t where this system
// has none.
func StartSandboxed(t *testing.T, a plugins.Approvals, root string) *plugins.Plugin {
	t.Helper()
	if sandbox.ABI() < 1 {
		t.Skip("this system has no sandbox for plugins")
	}
	broker := filepath.Join(t.TempDir(), "dispatchyard")
	build := exec.CommandContext(t.Context(), "go", "build", "-o", broker, "./cmd/dispatchyard") //nolint:gosec // into the test's own folder
	build.Dir = root
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build ./cmd/dispatchyard: %v\n%s", err, out)
	}
	return start(t, a, []string{broker, "plugins", "sandbox"})
}

func start(t *testing.T, a plugins.Approvals, box []string) *plugins.Plugin {
	t.Helper()
	h := &plugins.Host{Dir: Dir(t), Approvals: a, Logger: slog.New(slog.NewTextHandler(os.Stderr, nil)), Sandbox: box}
	p, err := h.Start(t.Context(), a.Plugins[0].Name)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Stop() })
	return p
}

// StartUnconfigured runs the approved program a names with the environment
// the plugin host gives it, and returns a connection to it once it serves. It
// was not handed its grants. It is stopped when t ends.
func StartUnconfigured(t *testing.T, a plugins.Approvals) *grpc.ClientConn {
	t.Helper()
	dir := Dir(t)
	sock := filepath.Join(dir, "plugin.sock")
	ctx, stop := context.WithCancel(context.WithoutCancel(t.Context()))
	cmd := exec.CommandContext(ctx, a.Plugins[0].Program) //nolint:gosec // the program under test
	cmd.Env, cmd.Dir, cmd.Stderr = []string{plugins.EnvSocket + "=" + sock}, dir, os.Stderr
	if err := cmd.Start(); err != nil {
		stop()
		t.Fatal(err)
	}
	t.Cleanup(func() { stop(); _ = cmd.Wait() })
	conn, err := grpc.NewClient("unix:"+sock, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	wait, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if _, err := healthpb.NewHealthClient(conn).Check(wait, &healthpb.HealthCheckRequest{}, grpc.WaitForReady(true)); err != nil {
		t.Fatalf("the plugin does not serve: %v", err)
	}
	return conn
}
