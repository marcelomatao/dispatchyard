package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPluginsServeUsageErrors(t *testing.T) {
	brokers := filepath.Join(t.TempDir(), "plugins.json")
	if err := os.WriteFile(brokers, []byte(`{"plugins":[{"name":"slack","socket":"/run/dy/slack.sock"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	full := func(more ...string) []string {
		return append([]string{"plugins", "serve", "--plugins-file", brokers, "--name", "slack", "--socket", "/run/dy/s"}, more...)
	}
	for name, c := range map[string]struct {
		args []string
		exit int
		want string
	}{
		"nothing":               {[]string{"plugins", "serve"}, 2, "--plugins-file"},
		"no socket":             {[]string{"plugins", "serve", "--plugins-file", brokers, "--name", "slack"}, 2, "--socket"},
		"another sandbox":       {full("--sandbox", "chroot"), 2, "landlock or none"},
		"no such file":          {[]string{"plugins", "serve", "--plugins-file", brokers + "x", "--name", "a", "--socket", "/s"}, 2, "plugins file"},
		"the broker's own file": {full("--sandbox", "none"), 1, "names a socket"},
	} {
		var out bytes.Buffer
		if exit := Run(t.Context(), c.args, "dev", &out, &out); exit != c.exit || !strings.Contains(out.String(), c.want) {
			t.Errorf("%s: exit %d, want %d with %q:\n%s", name, exit, c.exit, c.want, out.String())
		}
	}
}
