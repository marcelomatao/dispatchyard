package cli

import (
	"cmp"
	"context"
	"log/slog"
	"slices"

	runnerv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/plugin/runner/v1"
	"github.com/marcelomatao/dispatchyard/internal/config"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/plugins"
	"github.com/marcelomatao/dispatchyard/internal/steprun"
)

// openRunners starts each runner plugin that byMachine names, once, and
// returns the runner of each machine, and stop, which stops them.
func openRunners(ctx context.Context, file, dir string, byMachine map[config.RunnerMachine]string, log *slog.Logger,
) (map[steprun.Machine]steprun.Runner, func(), error) {
	started := map[string]*plugins.Plugin{}
	stop := func() {
		for _, p := range started {
			_ = p.Stop()
		}
	}
	runners := map[steprun.Machine]steprun.Runner{}
	machines := make([]config.RunnerMachine, 0, len(byMachine))
	for m := range byMachine {
		machines = append(machines, m)
	}
	slices.SortFunc(machines, func(a, b config.RunnerMachine) int {
		return cmp.Or(cmp.Compare(a.Customer, b.Customer), cmp.Compare(a.Machine, b.Machine))
	})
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
		runners[steprun.Machine{Customer: eventlog.CustomerID(m.Customer), Name: m.Machine}] = steprun.Runner{Name: name, Client: runnerv1.NewRunnerClient(p.Conn)}
	}
	return runners, stop, nil
}
