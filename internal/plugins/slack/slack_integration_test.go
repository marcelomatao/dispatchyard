//go:build integration && linux

package slack_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	notifierv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/plugin/notifier/v1"
	"github.com/marcelomatao/dispatchyard/internal/plugins/contract"
	"github.com/marcelomatao/dispatchyard/internal/plugins/plugintest"
	"github.com/marcelomatao/dispatchyard/internal/plugins/slack"
)

// fakeSlack is Slack's chat.postMessage, which keeps what it was posted.
type fakeSlack struct {
	mu    sync.Mutex
	posts []map[string]any
	auth  []string
	fail  string
}

func (f *fakeSlack) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/api/chat.postMessage" || r.Method != http.MethodPost {
		http.NotFound(w, r)
		return
	}
	b, _ := io.ReadAll(r.Body)
	var post map[string]any
	_ = json.Unmarshal(b, &post)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.auth = append(f.auth, r.Header.Get("Authorization"))
	if f.fail != "" {
		_, _ = io.WriteString(w, `{"ok":false,"error":"`+f.fail+`"}`)
		return
	}
	f.posts = append(f.posts, post)
	_, _ = io.WriteString(w, `{"ok":true}`)
}

func startSlack(t *testing.T, f *fakeSlack) notifierv1.NotifierClient {
	t.Helper()
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	_, a := plugintest.Install(t, "github.com/marcelomatao/dispatchyard/cmd/dispatchyard-slack", "dispatchyard-slack",
		slack.Manifest, map[string]string{"token": "xoxb-test", "channel": "C0BLOCKERS", "api": srv.URL + "/api",
			"server": srv.Listener.Addr().String()})
	return notifierv1.NewNotifierClient(plugintest.Start(t, a).Conn)
}

// The plugin, run by the plugin host, posts the blocker to the channel it
// was granted, as its bot, with the agent's text escaped.
func TestIntegrationABlockerIsPostedToTheChosenChannel(t *testing.T) {
	f := &fakeSlack{}
	n := startSlack(t, f)
	_, err := n.Notify(t.Context(), &notifierv1.NotifyRequest{
		BlockerId: "b1", Customer: "acme", Level: "D", Question: "Ship it to <!channel>?",
		Link: "https://dy.example.com/board/blockers/b1?customer=acme",
	})
	if err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.posts) != 1 || f.auth[0] != "Bearer xoxb-test" {
		t.Fatalf("posts %v, auth %v", f.posts, f.auth)
	}
	p := f.posts[0]
	text, _ := p["text"].(string)
	if p["channel"] != "C0BLOCKERS" || p["unfurl_links"] != false || !strings.Contains(text, "Ship it to &lt;!channel&gt;?") ||
		!strings.Contains(text, "|Open it on the board>") {
		t.Errorf("post %v", p)
	}
}

func TestIntegrationSlacksRefusalIsAnError(t *testing.T) {
	n := startSlack(t, &fakeSlack{fail: "channel_not_found"})
	_, err := n.Notify(t.Context(), &notifierv1.NotifyRequest{BlockerId: "b1", Customer: "acme", Level: "D", Question: "q"})
	if status.Code(err) != codes.Unavailable || !strings.Contains(err.Error(), "channel_not_found") {
		t.Errorf("Notify = %v, want Unavailable naming Slack's error", err)
	}
}

// The plugin passes the contract every notifier plugin must pass.
func TestIntegrationSlackPassesTheNotifierContract(t *testing.T) {
	srv := httptest.NewServer(&fakeSlack{})
	t.Cleanup(srv.Close)
	_, a := plugintest.Install(t, "github.com/marcelomatao/dispatchyard/cmd/dispatchyard-slack", "dispatchyard-slack",
		slack.Manifest, map[string]string{"token": "xoxb-test", "channel": "C0BLOCKERS", "api": srv.URL + "/api",
			"server": srv.Listener.Addr().String()})
	contract.Notifier(t, plugintest.Start(t, a).Conn)
}
