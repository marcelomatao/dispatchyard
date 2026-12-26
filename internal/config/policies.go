package config

import (
	"fmt"
	"strings"
)

// Policies is PolicyPlugins read: each language's plugin. Validate has
// checked it.
func (s Settings) Policies() map[string]string {
	m, _ := parsePolicies(s.PolicyPlugins)
	return m
}

func parsePolicies(v string) (map[string]string, error) {
	m := map[string]string{}
	for pair := range strings.SplitSeq(v, ",") {
		if pair = strings.TrimSpace(pair); pair == "" {
			continue
		}
		language, plugin, ok := strings.Cut(pair, "=")
		language, plugin = strings.TrimSpace(language), strings.TrimSpace(plugin)
		switch {
		case !ok || language == "" || plugin == "" || strings.Contains(plugin, "="):
			return nil, fmt.Errorf("%q is not language=plugin", pair)
		case m[language] != "":
			return nil, fmt.Errorf("the language %s is named twice", language)
		}
		m[language] = plugin
	}
	return m, nil
}
