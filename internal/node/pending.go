package node

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// pendingDir is the folder, in the agent's own, of the peaks it measured
// and has not yet sent: one file per lease, kept until the brokers take
// it, across outages and restarts.
const pendingDir = "pending"

// pending keeps the measurements the brokers have not taken yet.
type pending struct {
	dir string
	log *slog.Logger
	mu  sync.Mutex // one flush at a time
}

func newPending(agentDir string, log *slog.Logger) (*pending, error) {
	dir := filepath.Join(agentDir, pendingDir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("node: make %s: %w", dir, err)
	}
	return &pending{dir: dir, log: log}, nil
}

// keep saves lease id's peak until it is sent.
func (p *pending) keep(id string, peak uint64) error {
	name, err := leaseName(id)
	if err != nil {
		return err
	}
	b, err := json.Marshal(Peak{MemoryBytes: peak})
	if err != nil {
		return err
	}
	return replaceFile(filepath.Join(p.dir, name+".json"), b)
}

// flush sends each kept peak with send, and forgets the ones the brokers
// took or refused for good: a lease they do not know on this machine, or
// one measured already. The rest wait for the next flush.
func (p *pending) flush(ctx context.Context, send func(ctx context.Context, id string, peak Peak) error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	names, err := filepath.Glob(filepath.Join(p.dir, "dy-*.json"))
	if err != nil {
		return
	}
	for _, path := range names {
		id := strings.TrimSuffix(strings.TrimPrefix(filepath.Base(path), "dy-"), ".json")
		b, err := os.ReadFile(path) //nolint:gosec // the agent's own folder
		var peak Peak
		if err == nil {
			err = json.Unmarshal(b, &peak)
		}
		if err != nil {
			p.log.WarnContext(ctx, "a kept peak cannot be read; it is dropped", "lease", id, "err", err)
			_ = os.Remove(path)
			continue
		}
		err = send(ctx, id, peak)
		var refused *RefusedError
		switch {
		case err == nil:
		case errors.As(err, &refused) && (refused.Status == http.StatusNotFound || refused.Status == http.StatusConflict):
			p.log.WarnContext(ctx, "the brokers refused a step's peak; it is dropped", "lease", id, "err", err)
		default:
			p.log.InfoContext(ctx, "a step's peak waits for the brokers", "lease", id, "err", err)
			continue
		}
		if err := os.Remove(path); err != nil {
			p.log.WarnContext(ctx, "forget a sent peak", "lease", id, "err", err)
		}
	}
}

// replaceFile writes b to path, for its owner only, through a rename.
func replaceFile(path string, b []byte) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return fmt.Errorf("node: write %s: %w", path, err)
	}
	if err := os.Rename(tmp, path); err != nil {
		return errors.Join(fmt.Errorf("node: write %s: %w", path, err), os.Remove(tmp))
	}
	return nil
}
