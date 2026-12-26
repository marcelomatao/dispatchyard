package cli

import (
	"context"
	"log/slog"
	"maps"
	"slices"

	agentprotocolv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/plugin/agentprotocol/v1"
	"github.com/marcelomatao/dispatchyard/internal/agentproto"
	"github.com/marcelomatao/dispatchyard/internal/plugins"
	"github.com/marcelomatao/dispatchyard/internal/server"
)

// openSpeakers starts the agent protocol plugins of agents for sessions, each
// to speak for the agents that agents has under its name, and returns stop,
// which stops them.
func openSpeakers(ctx context.Context, at pluginPlace, agents map[string]map[string]bool, sessions *server.AgentSessions, log *slog.Logger) (stop func(), _ error) {
	var started []*plugins.Plugin
	stop = func() {
		for _, p := range started {
			_ = p.Stop()
		}
	}
	for _, name := range slices.Sorted(maps.Keys(agents)) {
		p, err := startPlugin(ctx, at, name, "agent_protocol", log)
		if err != nil {
			stop()
			return nil, err
		}
		started = append(started, p)
		sessions.Speakers = append(sessions.Speakers,
			agentproto.Speaker{Name: name, Client: agentprotocolv1.NewAgentProtocolClient(p.Conn), Agents: agents[name]})
	}
	return stop, nil
}
