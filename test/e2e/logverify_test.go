//go:build e2e

package e2e

import (
	"database/sql"
	"errors"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/eventlog/storetest"
	"github.com/marcelomatao/dispatchyard/internal/store/sqlite"
)

// TestE2ELogVerify writes a local log, then runs the binary's ctl log verify
// on it before and after a row is changed in the file.
func TestE2ELogVerify(t *testing.T) {
	path := filepath.Join(t.TempDir(), "log.db")
	s, err := sqlite.Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	events := storetest.Events("acme", eventlog.Anchor{}, 6)
	if err := s.Append(t.Context(), eventlog.Anchor{}, events); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	verify := func() (int, string) {
		out, err := exec.CommandContext(t.Context(), binary, "ctl", "log", "verify", "--sqlite", path, "--all").Output()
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
	if code, out := verify(); code != 0 || out != "customer \"acme\": sound, 6 events\n" {
		t.Fatalf("a sound log: exit %d, output %q", code, out)
	}

	changed := events[1]
	changed.Data = []byte(`{"n":"forged"}`)
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close() //nolint:errcheck // test cleanup
	if _, err := db.ExecContext(t.Context(), "UPDATE events SET body = ? WHERE seq = 2", changed.MarshalCanonical()); err != nil {
		t.Fatal(err)
	}
	if code, out := verify(); code != 1 || !strings.HasPrefix(out, "customer \"acme\": broken at seq 2: ") {
		t.Fatalf("a changed event: exit %d, output %q; want 1 and the break at seq 2", code, out)
	}
}
