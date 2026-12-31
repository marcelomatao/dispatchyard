package cli

import (
	"bytes"
	"database/sql"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/checkpoint"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/eventlog/storetest"
	"github.com/marcelomatao/dispatchyard/internal/store/sqlite"
)

// sqliteLog writes n events for each customer to a new SQLite log file and
// returns its path.
func sqliteLog(t *testing.T, n int, customers ...eventlog.CustomerID) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "log.db")
	s, err := sqlite.Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close() //nolint:errcheck // test setup
	for _, c := range customers {
		if err := s.Append(t.Context(), eventlog.Anchor{}, storetest.Events(c, eventlog.Anchor{}, n)); err != nil {
			t.Fatal(err)
		}
	}
	return path
}

// rewrite replaces the stored body of customer's event at seq with the same
// event with another subject, keeping its stored hash, as a forger who does
// not know to reseal would.
func rewrite(t *testing.T, path string, customer eventlog.CustomerID, n int, seq uint64) {
	t.Helper()
	e := storetest.Events(customer, eventlog.Anchor{}, n)[seq-1]
	e.Subject = "rewritten"
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close() //nolint:errcheck // test setup
	if _, err := db.ExecContext(t.Context(), "UPDATE events SET body = ? WHERE customer = ? AND seq = ?",
		e.MarshalCanonical(), string(customer), int64(seq)); err != nil { //nolint:gosec // a small test seq
		t.Fatal(err)
	}
}

func runCLI(t *testing.T, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	var out, errOut bytes.Buffer
	code = Run(t.Context(), args, "dev", &out, &errOut)
	return code, out.String(), errOut.String()
}

func TestLogVerifySoundSQLiteLog(t *testing.T) {
	path := sqliteLog(t, 5, "acme")
	code, stdout, stderr := runCLI(t, "ctl", "log", "verify", "--sqlite", path, "--customer", "acme")
	if code != 0 || stdout != "customer \"acme\": sound, 5 events\n" {
		t.Fatalf("exit %d, stdout %q, stderr %q; want 0 and one sound line", code, stdout, stderr)
	}
}

func TestLogVerifyNamesTheFirstBrokenEvent(t *testing.T) {
	path := sqliteLog(t, 5, "acme")
	rewrite(t, path, "acme", 5, 3)
	code, stdout, stderr := runCLI(t, "ctl", "log", "verify", "--sqlite", path, "--customer", "acme")
	if code != 1 || !strings.HasPrefix(stdout, "customer \"acme\": broken at seq 3: ") {
		t.Fatalf("exit %d, stdout %q, stderr %q; want 1 and the break at seq 3", code, stdout, stderr)
	}
}

func TestLogVerifyAllCustomers(t *testing.T) {
	path := sqliteLog(t, 4, "globex", "acme")
	rewrite(t, path, "globex", 4, 2)
	code, stdout, stderr := runCLI(t, "ctl", "log", "verify", "--sqlite", path, "--all")
	lines := strings.Split(strings.TrimSuffix(stdout, "\n"), "\n")
	if code != 1 || len(lines) != 2 || lines[0] != "customer \"acme\": sound, 4 events" ||
		!strings.HasPrefix(lines[1], "customer \"globex\": broken at seq 2: ") {
		t.Fatalf("exit %d, stdout %q, stderr %q; want 1, acme sound and globex broken at seq 2", code, stdout, stderr)
	}

	empty := sqliteLog(t, 0)
	code, stdout, _ = runCLI(t, "ctl", "log", "verify", "--sqlite", empty, "--all")
	if code != 0 || !strings.Contains(stdout, "no customer") {
		t.Fatalf("an empty log: exit %d, stdout %q; want 0 and no customer", code, stdout)
	}
}

// A customer with no events has a sound, empty log.
func TestLogVerifyUnknownCustomer(t *testing.T) {
	path := sqliteLog(t, 2, "acme")
	code, stdout, _ := runCLI(t, "ctl", "log", "verify", "--sqlite", path, "--customer", "globex")
	if code != 0 || stdout != "customer \"globex\": sound, 0 events\n" {
		t.Fatalf("exit %d, stdout %q", code, stdout)
	}
}

// verify reads a log; it never creates one where there was none.
func TestLogVerifyMissingFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "missing.db")
	code, _, stderr := runCLI(t, "ctl", "log", "verify", "--sqlite", path, "--customer", "acme")
	if code != 1 || !strings.Contains(stderr, "missing.db") {
		t.Fatalf("exit %d, stderr %q; want 1 naming the file", code, stderr)
	}
	if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("verify created %s: %v", path, err)
	}
}

func TestLogVerifyUsageErrors(t *testing.T) {
	t.Setenv(dsnEnv, "")
	path := sqliteLog(t, 1, "acme")
	tests := map[string][]string{
		"no store":           {"--customer", "acme"},
		"an empty store":     {"--sqlite", "", "--customer", "acme"},
		"two stores":         {"--sqlite", path, "--postgres-schema", "dy", "--customer", "acme"},
		"no customer":        {"--sqlite", path},
		"customer and all":   {"--sqlite", path, "--customer", "acme", "--all"},
		"an argument":        {"--sqlite", path, "--customer", "acme", "extra"},
		"an unknown flag":    {"--sqlite", path, "--customer", "acme", "--bogus"},
		"an empty customer":  {"--sqlite", path, "--customer", ""},
		"a dsn file, sqlite": {"--sqlite", path, "--customer", "acme", "--postgres-dsn-file", path},
		"all on postgres":    {"--postgres-schema", "dy", "--all"},
		"no postgres dsn":    {"--postgres-schema", "dy", "--customer", "acme"},
	}
	for name, args := range tests {
		t.Run(name, func(t *testing.T) {
			code, stdout, stderr := runCLI(t, append([]string{"ctl", "log", "verify"}, args...)...)
			if code != 2 || stdout != "" || !strings.Contains(stderr, "usage: dispatchyard ctl log verify") {
				t.Fatalf("exit %d, stdout %q, stderr %q; want 2 and the usage help", code, stdout, stderr)
			}
		})
	}
}

func TestCtlUsage(t *testing.T) {
	for _, args := range [][]string{{"ctl"}, {"ctl", "log"}, {"ctl", "log", "check"}, {"ctl", "launch"}} {
		code, stdout, stderr := runCLI(t, args...)
		if code != 2 || stdout != "" || !strings.Contains(stderr, "log verify") {
			t.Errorf("%v: exit %d, stdout %q, stderr %q; want 2 and the ctl usage", args, code, stdout, stderr)
		}
	}
	if code, _, stderr := runCLI(t, "ctl", "--help"); code != 0 || !strings.Contains(stderr, "log verify") {
		t.Errorf("ctl --help: exit %d, stderr %q; want 0 and the ctl usage", code, stderr)
	}
}

// The DSN file holds a password, so one that others may read is refused, and
// so is a missing one.
func TestLogVerifyDSNFile(t *testing.T) {
	t.Setenv(dsnEnv, "")
	dir := t.TempDir()
	open := filepath.Join(dir, "open.dsn")
	if err := os.WriteFile(open, []byte("postgres://u:secret@127.0.0.1:1/db\n"), 0o644); err != nil { //nolint:gosec // the mode under test
		t.Fatal(err)
	}
	for _, file := range []string{open, filepath.Join(dir, "missing.dsn")} {
		code, _, stderr := runCLI(t, "ctl", "log", "verify", "--postgres-schema", "dy", "--customer", "acme",
			"--postgres-dsn-file", file)
		if code != 1 || !strings.Contains(stderr, filepath.Base(file)) || strings.Contains(stderr, "secret") {
			t.Fatalf("%s: exit %d, stderr %q; want 1 naming the file and no password", filepath.Base(file), code, stderr)
		}
	}
}

// signedSQLiteLog writes 5 events for acme with a checkpoint at the last one,
// and returns the log file, the checkpoint folder and the public key file.
func signedSQLiteLog(t *testing.T) (path, checkpoints, key string) {
	t.Helper()
	path = sqliteLog(t, 5, "acme")
	keys, checkpoints := t.TempDir(), t.TempDir()
	signer, err := checkpoint.GenerateKey(keys, "k1")
	if err != nil {
		t.Fatal(err)
	}
	store, err := checkpoint.NewFolderStore(checkpoints)
	if err != nil {
		t.Fatal(err)
	}
	head := storetest.Events("acme", eventlog.Anchor{}, 5)[4].Anchor()
	cp, err := signer.Sign("acme", head, time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Append(t.Context(), cp); err != nil {
		t.Fatal(err)
	}
	return path, checkpoints, filepath.Join(keys, "k1.pub")
}

func TestLogVerifyChecksCheckpoints(t *testing.T) {
	path, checkpoints, key := signedSQLiteLog(t)
	args := []string{"ctl", "log", "verify", "--sqlite", path, "--customer", "acme"}
	withCheckpoints := append(args[:len(args):len(args)], "--checkpoints", checkpoints, "--checkpoint-key", key)
	if code, stdout, stderr := runCLI(t, withCheckpoints...); code != 0 {
		t.Fatalf("sound log and checkpoint: exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}

	// The last event rewritten and resealed: only the checkpoint shows it.
	events := storetest.Events("acme", eventlog.Anchor{}, 5)
	tip := events[4]
	tip.Subject = "rewritten"
	tip = tip.Seal(events[3].Anchor())
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close() //nolint:errcheck // test setup
	if _, err := db.ExecContext(t.Context(), "UPDATE events SET body = ?, hash = ? WHERE seq = 5",
		tip.MarshalCanonical(), tip.Hash[:]); err != nil {
		t.Fatal(err)
	}
	if code, stdout, _ := runCLI(t, args...); code != 0 {
		t.Fatalf("chain only over a resealed tip: exit %d, stdout %q; want 0", code, stdout)
	}
	code, stdout, stderr := runCLI(t, withCheckpoints...)
	if code != 1 || !strings.HasPrefix(stdout, "customer \"acme\": broken at seq 5: ") {
		t.Fatalf("exit %d, stdout %q, stderr %q; want 1 and the break at seq 5", code, stdout, stderr)
	}
}

// The steps of docs/production.md after a restore that lost events: log verify
// says where the log ends, the old checkpoints are moved away and kept, and
// the broker signs new ones of the log as it is.
func TestCheckpointsStartAgainAfterARestoreThatLostEvents(t *testing.T) {
	_, checkpoints, key := signedSQLiteLog(t) // of 5 events
	path := sqliteLog(t, 3, "acme")           // the restored backup
	verified := func(folder string) (int, string) {
		code, stdout, _ := runCLI(t, "log", "verify", "--sqlite", path, "--customer", "acme", "--checkpoints", folder, "--checkpoint-key", key)
		return code, stdout
	}
	take := func() error {
		log, err := sqlite.Open(t.Context(), path)
		if err != nil {
			t.Fatal(err)
		}
		defer log.Close() //nolint:errcheck // a test's log
		store, err := checkpoint.NewFolderStore(checkpoints)
		if err != nil {
			t.Fatal(err)
		}
		signer, err := checkpoint.LoadSigner(filepath.Dir(key), "k1")
		if err != nil {
			t.Fatal(err)
		}
		c, err := checkpoint.NewCheckpointer(log, store, signer, checkpoint.Policy{Every: 1000}, time.Now)
		if err != nil {
			t.Fatal(err)
		}
		_, _, err = c.Tick(t.Context(), "acme")
		return err
	}
	const early = "customer \"acme\": broken at seq 5: checkpoint: log ends before a checkpoint: the log ends at seq 3\n"
	guide, err := os.ReadFile("../../docs/production.md")
	if err != nil || !strings.Contains(string(guide), "broken at seq 5: checkpoint: log ends before a checkpoint: the log ends at seq 3\n") {
		t.Errorf("docs/production.md does not show the line, %v", err)
	}
	if code, out := verified(checkpoints); code != 1 || out != early {
		t.Fatalf("after the restore: exit %d, %q", code, out)
	}
	if err := take(); !errors.Is(err, checkpoint.ErrTruncated) {
		t.Errorf("a broker on the restored log: %v, want ErrTruncated", err)
	}
	old := checkpoints + "-lost"
	if err := os.Rename(checkpoints, old); err != nil {
		t.Fatal(err)
	}
	if err := take(); err != nil {
		t.Fatalf("the first checkpoint after the move: %v", err)
	}
	if code, out := verified(checkpoints); code != 0 {
		t.Errorf("with the new checkpoints: exit %d, %q; want 0", code, out)
	}
	if code, out := verified(old); code != 1 || out != early {
		t.Errorf("the old checkpoints no longer show what was signed: exit %d, %q", code, out)
	}
}

func TestLogVerifyCheckpointErrors(t *testing.T) {
	path, checkpoints, key := signedSQLiteLog(t)
	base := []string{"ctl", "log", "verify", "--sqlite", path, "--customer", "acme"}
	for name, args := range map[string][]string{
		"no key":         {"--checkpoints", checkpoints},
		"no checkpoints": {"--checkpoint-key", key},
		"not a .pub":     {"--checkpoints", checkpoints, "--checkpoint-key", strings.TrimSuffix(key, ".pub") + ".key"},
	} {
		if code, _, stderr := runCLI(t, append(base[:len(base):len(base)], args...)...); code != 2 {
			t.Errorf("%s: exit %d, stderr %q; want 2", name, code, stderr)
		}
	}
	missing := filepath.Join(t.TempDir(), "missing")
	if code, _, stderr := runCLI(t, append(base, "--checkpoints", missing, "--checkpoint-key", key)...); code != 1 ||
		!strings.Contains(stderr, "missing") {
		t.Errorf("a missing checkpoint folder: exit %d, stderr %q; want 1 naming it", code, stderr)
	}
	if _, err := os.Stat(missing); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("verify created the checkpoint folder: %v", err)
	}
}

// `dispatchyard log verify` is ctl log verify under the name the other
// operator commands use, with its own name in its usage.
func TestLogVerifyTopLevel(t *testing.T) {
	path := sqliteLog(t, 3, "acme")
	code, stdout, stderr := runCLI(t, "log", "verify", "--sqlite", path, "--customer", "acme")
	if code != 0 || stdout != "customer \"acme\": sound, 3 events\n" {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	code, _, stderr = runCLI(t, "log", "verify", "--sqlite", path)
	if code != 2 || !strings.Contains(stderr, "usage: dispatchyard log verify") || strings.Contains(stderr, "ctl") {
		t.Errorf("log verify with no customer: exit %d, stderr %q; want its own usage", code, stderr)
	}
	for _, args := range [][]string{{"log"}, {"log", "check"}} {
		code, stdout, stderr := runCLI(t, args...)
		if code != 2 || stdout != "" || !strings.Contains(stderr, "usage: dispatchyard log verify") {
			t.Errorf("%v: exit %d, stdout %q, stderr %q; want 2 and the usage", args, code, stdout, stderr)
		}
	}
}
