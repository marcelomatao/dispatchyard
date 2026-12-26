package config

import (
	"errors"
	"maps"
	"strings"
	"testing"
)

func TestPolicyPlugins(t *testing.T) {
	set := func(v string) func(*Settings) {
		return func(s *Settings) { s.PluginsFile, s.PolicyPlugins = "/etc/dispatchyard/plugins.json", v }
	}
	for name, s := range map[string]Settings{"local": goodLocal(), "cluster": goodCluster()} {
		got := with(s, set(" cedar=cedar, rego = opa ,"))
		if err := got.Validate(); err != nil || !maps.Equal(got.Policies(), map[string]string{"cedar": "cedar", "rego": "opa"}) {
			t.Errorf("%s: %v, %v", name, got.Policies(), err)
		}
		if n := len(s.Policies()); n != 0 {
			t.Errorf("%s: %d with none set", name, n)
		}
	}
	for v, says := range map[string]string{
		"cedar": "is not language=plugin", "=x": "is not language=plugin", "cedar=": "is not language=plugin",
		"cedar=a=b": "is not language=plugin", "cedar=a,cedar=b": "named twice",
	} {
		if err := with(goodLocal(), set(v)).Validate(); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), says) {
			t.Errorf("%q: %v, want an ErrInvalid with %q", v, err, says)
		}
	}
	noFile := with(goodLocal(), func(s *Settings) { s.PolicyPlugins = "cedar=cedar" })
	if err := noFile.Validate(); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "policy_plugins is set without plugins_file") {
		t.Errorf("no plugins file: %v", err)
	}
}
