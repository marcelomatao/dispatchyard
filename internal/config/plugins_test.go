package config

import (
	"errors"
	"strings"
	"testing"
)

// Plugins can be approved in either mode; their directory needs the file
// and an absolute path.
func TestValidatePlugins(t *testing.T) {
	plugins := func(s *Settings) {
		s.PluginsFile = "/etc/dispatchyard/plugins.json"
		s.PluginsDir = "/var/lib/dispatchyard/plugins"
	}
	for name, s := range map[string]Settings{"local": goodLocal(), "cluster": goodCluster()} {
		if err := with(s, plugins).Validate(); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		for what, change := range map[string]func(*Settings){
			"a directory without the file": func(s *Settings) { s.PluginsFile = "" },
			"a relative directory":         func(s *Settings) { s.PluginsDir = "plugins" },
		} {
			err := with(with(s, plugins), change).Validate()
			if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "plugins_dir") {
				t.Errorf("%s, %s: %v, want an ErrInvalid about plugins_dir", name, what, err)
			}
		}
		notifier := func(s *Settings) { s.NotifierPlugin = "slack" }
		if err := with(with(s, plugins), notifier).Validate(); err != nil {
			t.Errorf("%s, a notifier: %v", name, err)
		}
		err := with(s, notifier).Validate()
		if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "notifier_plugin is set without plugins_file") {
			t.Errorf("%s, a notifier without the file: %v", name, err)
		}
	}
}
