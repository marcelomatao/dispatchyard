//go:build integration && linux

package plugin

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	notifierv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/plugin/notifier/v1"
	"github.com/marcelomatao/dispatchyard/internal/plugins"
	"github.com/marcelomatao/dispatchyard/internal/plugins/plugintest"
)

// guideFile is a file that the guide has its reader save.
var guideFile = regexp.MustCompile("(?ms)^```[a-z]+ file=(\\S+)\n(.*?)^```$")

// guideFiles are the files of docs/plugin-kit.md, by name.
func guideFiles(t *testing.T) map[string]string {
	t.Helper()
	b, err := os.ReadFile("../../../docs/plugin-kit.md")
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, m := range guideFile.FindAllStringSubmatch(string(b), -1) {
		out[m[1]] = m[2]
	}
	if len(out) != 3 {
		t.Fatalf("the guide has %d files, want its manifest, its program and its test", len(out))
	}
	return out
}

// The sample in examples is the guide's plugin, letter for letter.
func TestIntegrationTheSampleIsTheGuides(t *testing.T) {
	for name, want := range guideFiles(t) {
		got, err := os.ReadFile(filepath.Join("../../../examples/webhook-notifier", name))
		if err != nil || string(got) != want {
			t.Errorf("examples/webhook-notifier/%s is not the guide's, %v: change both", name, err)
		}
	}
}

// An outside developer who follows docs/plugin-kit.md, in a module of their
// own, gets a plugin that passes its tests, is signed by the commands the
// guide gives, and starts under a broker that trusts their key.
func TestIntegrationThePluginOfTheGuide(t *testing.T) {
	repo, err := filepath.Abs("../../..")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	run := func(name string, args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), name, args...)
		cmd.Dir = dir
		// The module cache alone: what the guide needs, this repository
		// has already.
		cmd.Env = append(os.Environ(), "GOPROXY=off", "GOFLAGS=-mod=mod", "GONOSUMDB=*", "CGO_ENABLED=0")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%s %s: %v\n%s", name, strings.Join(args, " "), err, out)
		}
		return string(out)
	}
	for name, body := range guideFiles(t) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	run("go", "mod", "init", "example.com/webhook-notifier")
	run("go", "mod", "edit", "-replace=github.com/marcelomatao/dispatchyard="+repo, "-require=github.com/marcelomatao/dispatchyard@v0.0.0")
	run("go", "mod", "edit", "-json") // it parses
	seedModule(t, repo, dir)
	run("go", "test", "./...")

	cli := filepath.Join(t.TempDir(), "dispatchyard")
	build := exec.CommandContext(t.Context(), "go", "build", "-o", cli, "./cmd/dispatchyard")
	build.Dir = repo
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	run(cli, "plugins", "keygen", "--out", "acme.key")
	run("go", "build", "-trimpath", "-o", "webhook-notifier", ".")
	run(cli, "plugins", "sign", "--key", "acme.key", "./webhook-notifier")
	run(cli, "plugins", "verify", "--publisher-key", "acme.pub", "./webhook-notifier")

	// A broker that trusts the key starts it and tells of a blocker.
	posted := make(chan string, 1)
	hook := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		var b struct {
			Question string `json:"question"`
		}
		_ = json.NewDecoder(r.Body).Decode(&b)
		posted <- b.Question
	}))
	defer hook.Close()
	pub, err := os.ReadFile(filepath.Join(dir, "acme.pub"))
	if err != nil {
		t.Fatal(err)
	}
	secret := filepath.Join(dir, "webhook-key")
	if err := os.WriteFile(secret, []byte("a key of this test alone"), 0o600); err != nil {
		t.Fatal(err)
	}
	h := &plugins.Host{Dir: plugintest.Dir(t), Approvals: plugins.Approvals{
		Publishers: []plugins.Publisher{{Name: "acme", Key: strings.TrimSpace(string(pub))}},
		Plugins: []plugins.Approval{{Name: "webhook", Publisher: "acme", Program: filepath.Join(dir, "webhook-notifier"),
			Grants: map[string]string{"url": hook.URL, "key": secret, "server": strings.TrimPrefix(hook.URL, "http://")}}},
	}}
	p, err := h.Start(t.Context(), "webhook")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = p.Stop() }()
	if _, err := notifierv1.NewNotifierClient(p.Conn).Notify(context.WithoutCancel(t.Context()),
		&notifierv1.NotifyRequest{BlockerId: "blk_1", Customer: "acme", Level: "D", Question: "Ship it?"}); err != nil {
		t.Fatal(err)
	}
	if got := <-posted; got != "Ship it?" {
		t.Errorf("posted %q", got)
	}
}

// seedModule gives the module in dir the versions and checksums of repo's,
// so that go needs no network to add what the plugin imports.
func seedModule(t *testing.T, repo, dir string) {
	t.Helper()
	sum, err := os.ReadFile(filepath.Join(repo, "go.sum"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "go.sum"), sum, 0o600); err != nil {
		t.Fatal(err)
	}
}
