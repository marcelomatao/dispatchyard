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

// SpokenAgents is AgentProtocols read: for each plugin the agents it speaks
// for, as "customer/agent". Validate has checked it.
func (s Settings) SpokenAgents() map[string]map[string]bool {
	m, _ := parseSpoken(s.AgentProtocols)
	return m
}

func parseSpoken(v string) (map[string]map[string]bool, error) {
	m, seen := map[string]map[string]bool{}, map[string]bool{}
	for pair := range strings.SplitSeq(v, ",") {
		if pair = strings.TrimSpace(pair); pair == "" {
			continue
		}
		who, plugin, ok := strings.Cut(pair, "=")
		who, plugin = strings.TrimSpace(who), strings.TrimSpace(plugin)
		customer, agent, ok2 := strings.Cut(who, "/")
		switch {
		case !ok || !ok2 || customer == "" || agent == "" || plugin == "" || strings.ContainsAny(agent, "/ ") || strings.Contains(plugin, "="):
			return nil, fmt.Errorf("%q is not customer/agent=plugin", pair)
		case seen[who]:
			return nil, fmt.Errorf("agent %s is named twice", who)
		}
		seen[who] = true
		if m[plugin] == nil {
			m[plugin] = map[string]bool{}
		}
		m[plugin][who] = true
	}
	return m, nil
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
