//go:build integration && linux

package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	notifierv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/plugin/notifier/v1"
	"github.com/marcelomatao/dispatchyard/internal/config"
	"github.com/marcelomatao/dispatchyard/internal/plugins"
	"github.com/marcelomatao/dispatchyard/internal/plugins/plugintest"
	"github.com/marcelomatao/dispatchyard/internal/plugins/sandbox"
	"github.com/marcelomatao/dispatchyard/internal/plugins/slack"
)

// plugins serve runs the real Slack plugin, sandboxed where the kernel can,
// away from the broker, whose own plugins file holds a socket and no token,
// and which posts through it.
func TestIntegrationPluginsServe(t *testing.T) {
	posts := &slackPosts{}
	fake := httptest.NewServer(posts)
	defer fake.Close()
	file, _ := plugintest.Install(t, "github.com/marcelomatao/dispatchyard/cmd/dispatchyard-slack", "dispatchyard-slack",
		slack.Manifest, map[string]string{"token": "xoxb-test", "channel": "C0BLOCKERS", "api": fake.URL + "/api",
			"server": fake.Listener.Addr().String()})
	dir := plugintest.Dir(t)
	sock := filepath.Join(dir, "s")
	box := config.SandboxLandlock
	if sandbox.ABI() < 1 {
		box = config.SandboxNone
	}
	ctx, cancel := context.WithCancel(t.Context())
	var stderr bytes.Buffer
	done := make(chan int, 1)
	go func() {
		done <- Run(ctx, []string{"plugins", "serve", "--plugins-file", file, "--name", "slack", "--socket", sock,
			"--dir", dir, "--sandbox", box}, "dev", &stderr, &stderr)
	}()

	b, err := json.Marshal(map[string]any{"plugins": []any{map[string]any{"name": "slack", "socket": sock}}})
	if err != nil {
		t.Fatal(err)
	}
	brokers := filepath.Join(t.TempDir(), "plugins.json")
	if err := os.WriteFile(brokers, b, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := checkPlugins(brokers, ""); err != nil {
		t.Errorf("checkPlugins: %v", err)
	}
	if at, err := placePlugins(config.Settings{PluginsFile: brokers}); err != nil || at.sandbox != nil {
		t.Errorf("a broker that starts no plugin itself: %+v, %v; want no sandbox", at, err)
	}
	a, err := plugins.LoadApprovals(brokers)
	if err != nil {
		t.Fatal(err)
	}
	h := plugins.Host{Approvals: a, Logger: slog.New(slog.DiscardHandler)}
	p, err := h.Start(t.Context(), "slack")
	if err != nil {
		cancel()
		<-done
		t.Fatalf("%v\n%s", err, stderr.String())
	}
	if _, err := notifierv1.NewNotifierClient(p.Conn).Notify(t.Context(), &notifierv1.NotifyRequest{
		BlockerId: "blk_1", Customer: "acme", Level: "D", Question: "Ship it?", Link: "https://dy.example.com/board",
	}); err != nil {
		t.Errorf("Notify: %v", err)
	}
	_ = p.Stop()
	cancel()
	if code := <-done; code != 0 {
		t.Errorf("exit %d:\n%s", code, stderr.String())
	}
	if got := posts.all(); len(got) != 1 || !strings.Contains(got[0], "Ship it?") {
		t.Errorf("Slack got %q", got)
	}
}
