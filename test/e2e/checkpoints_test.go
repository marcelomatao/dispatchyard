//go:build e2e

package e2e

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/store/sqlite"
)

// TestE2ECheckpointsCatchARewrittenLog runs a local broker, raises two
// blockers, stops it, and checks the log against the checkpoints the
// broker signed: it passes. Then one event is rewritten in the SQLite file
// and every hash after it recomputed, as someone who can write the file
// would: the chain alone still verifies, but the log no longer matches its
// checkpoints.
func TestE2ECheckpointsCatchARewrittenLog(t *testing.T) {
	base, err := os.MkdirTemp("", "dy")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(base) })
	sock := filepath.Join(base, "run", "mcp.sock")
	data := filepath.Join(base, "data")
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()

	server := startLocalServer(ctx, t, sock, data)
	for _, q := range []string{"Tag release 1.2 now?", "Drop the old index?"} {
		raiseOnce(ctx, t, sock, map[string]any{
			"question": q, "options": []string{"yes", "wait"}, "holds_up": "the release", "level": "D",
		})
	}
	server.stop(t)
	info, err := os.Stat(filepath.Join(data, "checkpoint.key"))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("checkpoint.key: %v, %v; want mode 0600", info, err)
	}

	db := filepath.Join(data, "events.db")
	verify := func(withCheckpoints bool) (int, string) {
		t.Helper()
		args := []string{"log", "verify", "--sqlite", db, "--all"}
		if withCheckpoints {
			args = append(args, "--checkpoints", filepath.Join(data, "checkpoints"),
				"--checkpoint-key", filepath.Join(data, "checkpoint.pub"))
		}
		out, err := exec.CommandContext(ctx, binary, args...).Output()
		var exit *exec.ExitError
		switch {
		case err == nil:
			return 0, string(out)
		case errors.As(err, &exit):
			return exit.ExitCode(), string(out)
		}
		t.Fatalf("run dispatchyard: %v", err)
		return 0, ""
	}
	// Two sessions and two blockers; the final checkpoint covers them all.
	if code, out := verify(true); code != 0 || out != "customer \"local\": sound, 4 events\n" {
		t.Fatalf("a sound log with its checkpoints: exit %d, output %q", code, out)
	}

	rewriteAndReseal(t, db, "local", 2)
	if code, out := verify(false); code != 0 {
		t.Fatalf("the resealed log without checkpoints: exit %d, output %q; want it to pass, "+
			"which is why checkpoints are needed", code, out)
	}
	code, out := verify(true)
	if code != 1 || !strings.HasPrefix(out, "customer \"local\": broken at seq ") ||
		!strings.Contains(out, "does not match the log") {
		t.Errorf("the resealed log with its checkpoints: exit %d, output %q; want 1 and a mismatch", code, out)
	}
}

// rewriteAndReseal changes customer's event at seq in the SQLite log at
// path, and reseals it and every event after it, so the chain is whole.
func rewriteAndReseal(t *testing.T, path string, customer eventlog.CustomerID, seq uint64) {
	t.Helper()
	s, err := sqlite.Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	events, err := s.Read(t.Context(), customer, 1, 1000)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close() //nolint:errcheck // test cleanup
	prev := events[seq-2].Anchor()
	for _, e := range events[seq-1:] {
		if e.Seq == seq {
			e.Actor = "agent:someone-else"
		}
		e = e.Seal(prev)
		if _, err := db.ExecContext(t.Context(), "UPDATE events SET hash = ?, body = ? WHERE customer = ? AND seq = ?",
			e.Hash[:], e.MarshalCanonical(), string(customer), e.Seq); err != nil {
			t.Fatal(err)
		}
		prev = e.Anchor()
	}
}
