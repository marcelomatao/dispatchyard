package cli

import (
	"context"
	"log/slog"

	modelaccountv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/plugin/modelaccount/v1"
	"github.com/marcelomatao/dispatchyard/internal/server"
)

// openModelAccounts starts the model-account plugin name, if any, for
// sessions, and returns stop, which stops it.
func openModelAccounts(ctx context.Context, at pluginPlace, name string, sessions *server.AgentSessions, log *slog.Logger) (stop func(), _ error) {
	if name == "" {
		return func() {}, nil
	}
	p, err := startPlugin(ctx, at, name, "model_account", log)
	if err != nil {
		return nil, err
	}
	sessions.ModelAccounts = modelaccountv1.NewModelAccountClient(p.Conn)
	return func() { _ = p.Stop() }, nil
}
