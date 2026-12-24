//go:build integration && linux

package cli

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/blocker/answer"
	"github.com/marcelomatao/dispatchyard/internal/config"
	"github.com/marcelomatao/dispatchyard/internal/plugins/plugintest"
	"github.com/marcelomatao/dispatchyard/internal/plugins/slack"
	"github.com/marcelomatao/dispatchyard/internal/sealing"
)

// slackPosts is a fake Slack that keeps the text of each post.
type slackPosts struct {
	mu    sync.Mutex
	texts []string
}

func (s *slackPosts) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var post struct {
		Text string `json:"text"`
	}
	b, _ := io.ReadAll(r.Body)
	_ = json.Unmarshal(b, &post)
	s.mu.Lock()
	s.texts = append(s.texts, post.Text)
	s.mu.Unlock()
	_, _ = io.WriteString(w, `{"ok":true}`)
}

func (s *slackPosts) all() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.texts...)
}

// A blocker only a person may answer, raised on a cluster broker, is
// posted to the chosen Slack channel through the Slack plugin, with its
// question and its link and without its evidence; one a manager agent
// may answer is not posted.
func TestIntegrationABlockerThatNeedsAPersonIsPostedToSlack(t *testing.T) {
	schema, app, ownerDSN, appDSN := emptySchema(t)
	if code, out := migrate(t, schema, app, ownerDSN); code != 0 {
		t.Fatalf("migrate: exit %d:\n%s", code, out)
	}
	dir := t.TempDir()
	if _, err := sealing.GenerateMasterKey(filepath.Join(dir, "master.key")); err != nil {
		t.Fatal(err)
	}
	if _, err := answer.GenerateKeyFile(filepath.Join(dir, "answer.key")); err != nil {
		t.Fatal(err)
	}
	s := config.Settings{
		Mode: config.ModeCluster, PostgresDSN: appDSN, PostgresSchema: schema,
		MasterKeyFile: filepath.Join(dir, "master.key"), KeysDir: filepath.Join(dir, "keys"),
		AnswerKeyFile: filepath.Join(dir, "answer.key"),
	}
	sessions, _, closeSessions, err := openClusterSessions(t.Context(), s, nil)
	if err != nil {
		t.Fatal(err)
	}
	posts := &slackPosts{}
	fake := httptest.NewServer(posts)
	defer fake.Close()
	pluginsFile, _ := plugintest.Install(t, "github.com/marcelomatao/dispatchyard/cmd/dispatchyard-slack", "dispatchyard-slack",
		slack.Manifest, map[string]string{"token": "xoxb-test", "channel": "C0BLOCKERS", "api": fake.URL + "/api",
			"server": fake.Listener.Addr().String()})
	notifier, stopNotifier, err := openNotifier(t.Context(), pluginPlace{file: pluginsFile, dir: plugintest.Dir(t), sandbox: testSandbox()},
		"slack", "https://dy.example.com", nil)
	if err != nil {
		t.Fatal(err)
	}
	sessions.Raised = notifier.Raised
	b := startTestCluster(t, sessions)
	closeAfter(t, b, closeSessions)

	acme := b.connect(t, "build-bot")
	session := callTool(t, acme, "register", map[string]any{})["session_id"].(string)
	evidence := []map[string]any{{"text": "SECRET-EVIDENCE-TEXT", "source": "ci-log",
		"seen_at": time.Now().UTC().Format(time.RFC3339)}}
	id := callTool(t, acme, "raise_blocker", map[string]any{
		"session_id": session, "question": "Ship the release to <!channel>?", "holds_up": "the release",
		"level": "D", "evidence": evidence,
	})["blocker_id"].(string)
	callTool(t, acme, "raise_blocker", map[string]any{
		"session_id": session, "question": "Which test runner?", "holds_up": "the tests", "level": "C",
	})
	stopNotifier()
	got := posts.all()
	if len(got) != 1 {
		t.Fatalf("Slack got %d posts, want the level D blocker's alone: %q", len(got), got)
	}
	if !strings.Contains(got[0], "Ship the release to &lt;!channel&gt;?") ||
		!strings.Contains(got[0], "<https://dy.example.com/board/blockers/"+id+"?customer=") {
		t.Errorf("the post: %q", got[0])
	}
	if strings.Contains(got[0], "SECRET-EVIDENCE") || strings.Contains(got[0], "ci-log") || strings.Contains(got[0], "the release\n") {
		t.Errorf("the post holds the evidence: %q", got[0])
	}
}
