package cli

import (
	"context"
	"log/slog"
	"slices"

	runnerv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/plugin/runner/v1"
	"github.com/marcelomatao/dispatchyard/internal/plugins"
	"github.com/marcelomatao/dispatchyard/internal/steprun"
)

// openRunners starts each runner plugin that byMachine names, once, and
// returns the runner of each machine, and stop, which stops them.
func openRunners(ctx context.Context, file, dir string, byMachine map[string]string, log *slog.Logger) (map[string]steprun.Runner, func(), error) {
	started := map[string]*plugins.Plugin{}
	stop := func() {
		for _, p := range started {
			_ = p.Stop()
		}
	}
	runners := map[string]steprun.Runner{}
	machines := make([]string, 0, len(byMachine))
	for m := range byMachine {
		machines = append(machines, m)
	}
	slices.Sort(machines)
	for _, m := range machines {
		name := byMachine[m]
		p := started[name]
		if p == nil {
			var err error
			if p, err = startPlugin(ctx, file, dir, name, "runner", log); err != nil {
				stop()
				return nil, nil, err
			}
			started[name] = p
		}
		runners[m] = steprun.Runner{Name: name, Client: runnerv1.NewRunnerClient(p.Conn)}
	}
	return runners, stop, nil
}
