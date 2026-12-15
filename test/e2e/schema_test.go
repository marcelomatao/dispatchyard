//go:build e2e

package e2e

import (
	"database/sql"
	"errors"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/marcelomatao/dispatchyard/internal/store/sqlite"
)

// TestE2ENewerSchemaStops runs the binary on a log file at a schema version
// newer than it knows, and checks it stops with a message naming both.
func TestE2ENewerSchemaStops(t *testing.T) {
	path := filepath.Join(t.TempDir(), "log.db")
	s, err := sqlite.Open(t.Context(), path)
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
	if _, err := db.ExecContext(t.Context(), "UPDATE schema_version SET version = 99"); err != nil {
		t.Fatal(err)
	}

	out, err := exec.CommandContext(t.Context(), binary, "ctl", "log", "verify", "--sqlite", path, "--all").CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 {
		t.Fatalf("dispatchyard on a version 99 file: err %v, want exit status 1\n%s", err, out)
	}
	if !strings.Contains(string(out), "version 99") || !strings.Contains(string(out), "version 1") {
		t.Errorf("dispatchyard printed %q, want both schema versions named", out)
	}
}
