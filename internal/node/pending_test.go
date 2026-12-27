package node

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"testing"
)

// A kept peak survives failed sends, and a new pending on the same folder,
// as after a restart; it is forgotten once the brokers take it or refuse
// it for good.
func TestPendingPeaks(t *testing.T) {
	dir := t.TempDir()
	p, err := newPending(dir, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	for id, peak := range map[string]uint64{"lse_1": 100, "lse_2": 200, "lse_3": 300} {
		if err := p.keep(id, Peak{MemoryBytes: peak}); err != nil {
			t.Fatal(err)
		}
	}
	if err := p.keep("../x", Peak{MemoryBytes: 1}); err == nil {
		t.Error("a lease id that is not one was kept")
	}
	down := errors.New("connection refused")
	p.flush(t.Context(), func(context.Context, string, Peak) error { return down })
	p.flush(t.Context(), func(context.Context, string, Peak) error {
		return &RefusedError{Status: http.StatusServiceUnavailable}
	})

	restarted, err := newPending(dir, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	sent := map[string]uint64{}
	restarted.flush(t.Context(), func(_ context.Context, id string, peak Peak) error {
		switch id {
		case "lse_2":
			return &RefusedError{Status: http.StatusConflict}
		case "lse_3":
			return down
		}
		sent[id] = peak.MemoryBytes
		return nil
	})
	if len(sent) != 1 || sent["lse_1"] != 100 {
		t.Errorf("sent %v, want lse_1's 100", sent)
	}
	left, _ := filepath.Glob(filepath.Join(dir, pendingDir, "*"))
	if len(left) != 1 || filepath.Base(left[0]) != "dy-lse_3.json" {
		t.Errorf("kept %v, want lse_3 alone", left)
	}
	if info, err := os.Stat(left[0]); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("a kept peak: %v, %v", info, err)
	}
}
