//go:build integration

package mcptransport

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/blocker"
	"github.com/marcelomatao/dispatchyard/internal/sealing"
	"github.com/marcelomatao/dispatchyard/internal/store/sqlite"
)

// An agent on the socket registers and raises a blocker. The blocker is in
// the local customer's SQLite log, where neither its text nor the secret
// it carried is in any stored byte, and it reads back masked through
// blocker.Open. Raised again, it gets the same id and nothing is added.
func TestIntegrationSocketAgentRaisesABlocker(t *testing.T) {
	dir := t.TempDir()
	store, err := sqlite.Open(t.Context(), filepath.Join(dir, "events.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	master, err := sealing.GenerateMasterKey(filepath.Join(dir, "master.key"))
	if err != nil {
		t.Fatal(err)
	}
	keyStore, err := sealing.OpenFileKeyStore(filepath.Join(dir, "keys"))
	if err != nil {
		t.Fatal(err)
	}
	keys := sealing.NewKeyring(master, keyStore)
	clock := &fakeClock{now: t0}
	cs := connectSocket(t, serveWithLog(t, ServerOptions{Version: "test", Log: store, Clock: clock.Now, Keys: keys}))

	var reg registerOut
	call(t, cs, "register", map[string]any{"label": "ledger close"}, &reg)
	const (
		secret   = "ghp_FAKEexample000000000000000000000000X"
		question = "May the quarterly ledger close run with token "
		holdsUp  = "closing the quarterly ledger"
		evidence = "the reconciliation report balances"
	)
	args := map[string]any{
		"session_id": reg.SessionID,
		"question":   question + secret + "?",
		"options":    []string{"run it now", "wait for finance"},
		"holds_up":   holdsUp,
		"level":      "D",
		"deadline":   timestamp(t0.Add(time.Hour)),
		"evidence": []map[string]any{{
			"seen_at": timestamp(t0.Add(-time.Minute)), "text": evidence, "source": "reports/q4.csv",
		}},
		"kind": "close-books", "repo": "acme/finance",
	}
	var out raiseBlockerOut
	call(t, cs, "raise_blocker", args, &out)
	if out.BlockerID == "" {
		t.Fatal("no blocker id")
	}

	events, err := store.Read(t.Context(), LocalCustomer, 1, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 2 || events[1].Type != blocker.RaisedType || events[1].Subject != out.BlockerID {
		t.Fatalf("the local log holds %+v", events)
	}
	stored := events[1]
	b, err := blocker.Open(t.Context(), keys, LocalCustomer, stored)
	if err != nil {
		t.Fatal(err)
	}
	if b.Question != question+"[masked:github-token]?" || b.HoldsUp != holdsUp || b.Level != blocker.LevelD ||
		b.SessionID != reg.SessionID || len(b.Evidence) != 1 || b.Evidence[0].Text != evidence ||
		b.Kind != "close-books" || b.Repo != "acme/finance" {
		t.Errorf("read back %+v", b)
	}

	// Raised again, it is a duplicate.
	var again raiseBlockerOut
	call(t, cs, "raise_blocker", args, &again)
	if again.BlockerID != out.BlockerID {
		t.Errorf("raised again: %s, want %s", again.BlockerID, out.BlockerID)
	}
	if head, err := store.Head(t.Context(), LocalCustomer); err != nil || head.Seq != 2 {
		t.Errorf("the log is at seq %d (%v), want 2", head.Seq, err)
	}

	// No stored byte holds the text or the secret: not the event, not any
	// file of the log, its journal or the key store.
	plain := []string{secret, "quarterly ledger", "reconciliation report", "wait for finance", "reports/q4.csv",
		"close-books", "acme/finance"}
	forms := map[string][]byte{"the canonical event": stored.MarshalCanonical(), "the event data": stored.Data}
	if err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := os.ReadFile(path) //nolint:gosec // a file of the test's own temp dir
		forms[path] = data
		return err
	}); err != nil {
		t.Fatal(err)
	}
	for name, data := range forms {
		for _, p := range plain {
			if bytes.Contains(data, []byte(p)) || bytes.Contains(bytes.ToLower(data), []byte(strings.ToLower(p))) {
				t.Errorf("%s holds %q", name, p)
			}
		}
	}
}
