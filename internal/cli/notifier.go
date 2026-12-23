package cli

import (
	"context"
	"fmt"
	"log/slog"

	notifierv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/plugin/notifier/v1"
	"github.com/marcelomatao/dispatchyard/internal/notify"
	"github.com/marcelomatao/dispatchyard/internal/plugins"
)

// startPlugin starts the plugin name that the plugins file approves, and
// checks that it is of kind.
func startPlugin(ctx context.Context, file, dir, name, kind string, log *slog.Logger) (*plugins.Plugin, error) {
	a, err := plugins.LoadApprovals(file)
	if err != nil {
		return nil, err
	}
	h := plugins.Host{Approvals: a, Dir: dir, Logger: log}
	p, err := h.Start(ctx, name)
	if err != nil {
		return nil, fmt.Errorf("start plugin %s: %w", name, err)
	}
	if p.Manifest.Kind != kind {
		_ = p.Stop()
		return nil, fmt.Errorf("plugin %s is of kind %s, not %s", name, p.Manifest.Kind, kind)
	}
	return p, nil
}

// openNotifier starts the notifier plugin name, if any, and returns what
// to call with each new blocker, and stop, which waits for the notices
// under way and stops the plugin. publicURL is the broker's address, for
// links to the board.
func openNotifier(ctx context.Context, file, dir, name, publicURL string, log *slog.Logger) (*notify.Notifier, func(), error) {
	if name == "" {
		return nil, func() {}, nil
	}
	p, err := startPlugin(ctx, file, dir, name, "notifier", log)
	if err != nil {
		return nil, nil, err
	}
	n := notify.New(notifierv1.NewNotifierClient(p.Conn), publicURL, log)
	return n, func() {
		n.Wait()
		_ = p.Stop()
	}, nil
}
