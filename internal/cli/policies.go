package cli

import (
	"context"
	"log/slog"
	"maps"
	"slices"

	policyv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/plugin/policy/v1"
	"github.com/marcelomatao/dispatchyard/internal/plugins"
	"github.com/marcelomatao/dispatchyard/internal/rules"
	"github.com/marcelomatao/dispatchyard/internal/server"
)

// openPolicies starts the policy plugin of each language for sessions, and
// returns stop, which stops them.
func openPolicies(ctx context.Context, at pluginPlace, byLanguage map[string]string, sessions *server.AgentSessions, log *slog.Logger) (stop func(), _ error) {
	started := map[string]*plugins.Plugin{}
	stop = func() {
		for _, p := range started {
			_ = p.Stop()
		}
	}
	ps := rules.Policies{}
	for _, language := range slices.Sorted(maps.Keys(byLanguage)) {
		name := byLanguage[language]
		if started[name] == nil {
			p, err := startPlugin(ctx, at, name, "policy", log)
			if err != nil {
				stop()
				return nil, err
			}
			started[name] = p
		}
		ps[language] = policyv1.NewPolicyClient(started[name].Conn)
	}
	sessions.Policies = ps
	return stop, nil
}
