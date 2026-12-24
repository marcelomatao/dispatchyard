package slack

import (
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	notifierv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/plugin/notifier/v1"
	"github.com/marcelomatao/dispatchyard/internal/plugins"
)

// An agent's question is text to show: it mentions no one, makes no link,
// and is cut when long.
func TestMessage(t *testing.T) {
	got := message(&notifierv1.NotifyRequest{
		BlockerId: "b1", Level: "D",
		Question: "Merge <!channel> & ping <@U123>? See <https://evil.example|here>",
		Deadline: timestamppb.New(time.Date(2026, 12, 24, 15, 0, 0, 0, time.UTC)),
		Link:     "https://dy.example.com/board/blockers/b1?customer=acme",
	})
	want := "A blocker needs a person (level D): Merge &lt;!channel&gt; &amp; ping &lt;@U123&gt;? " +
		"See &lt;https://evil.example|here&gt;\nNeeded by 2026-12-24 15:00 UTC.\n" +
		"<https://dy.example.com/board/blockers/b1?customer=acme|Open it on the board>"
	if got != want {
		t.Errorf("message =\n%s\nwant\n%s", got, want)
	}
	long := message(&notifierv1.NotifyRequest{Level: "D", Question: strings.Repeat("é", 2000), Link: "javascript:x"})
	if strings.Count(long, "é") != maxQuestion || strings.Contains(long, "javascript") {
		t.Errorf("a long question with a bad link: %q", long)
	}
}

func TestConfigureRefuses(t *testing.T) {
	good := map[string]string{"api": "https://slack.com/api", "token": "xoxb-1", "channel": "C0123ABCD"}
	if _, err := configure(good); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(map[string]string){
		"http off loopback": func(g map[string]string) { g["api"] = "http://slack.com/api" },
		"no token":          func(g map[string]string) { g["token"] = "" },
		"a channel's name":  func(g map[string]string) { g["channel"] = "#blockers" },
		"a person":          func(g map[string]string) { g["channel"] = "U0123ABCD" },
	} {
		g := map[string]string{}
		for k, v := range good {
			g[k] = v
		}
		change(g)
		if _, err := configure(g); err == nil {
			t.Errorf("%s: configured", name)
		}
	}
}

func TestManifest(t *testing.T) {
	m, err := plugins.ParseManifest(Manifest)
	if err != nil {
		t.Fatal(err)
	}
	if m.Name != Name || m.Kind != Kind || m.Version != Version || len(m.Needs) != 4 {
		t.Errorf("manifest %+v", m)
	}
}
