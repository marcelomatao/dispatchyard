package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRunServerHelpListsDataDir(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := Run(t.Context(), []string{"server", "--help"}, "dev", &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d", code)
	}
	if !strings.Contains(stderr.String(), "-data-dir") {
		t.Errorf("server help does not list -data-dir:\n%s", stderr.String())
	}
}

// A log the server cannot open stops it with an error before it listens:
// a data dir that is a file, and a log file others may read.
func TestRunServerRefusesALogItCannotOpen(t *testing.T) {
	notADir := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(notADir, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	openLog := t.TempDir()
	if err := os.WriteFile(filepath.Join(openLog, "events.db"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	for name, dir := range map[string]string{"a file": notADir, "a log others may read": openLog} {
		t.Run(name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			args := []string{"server", "--grpc-addr", "127.0.0.1:0", "--http-addr", "127.0.0.1:0",
				"--metrics-addr", "", "--data-dir", dir}
			if code := Run(t.Context(), args, "dev", &stdout, &stderr); code != 1 {
				t.Errorf("exit %d, want 1:\n%s", code, stderr.String())
			}
			if !strings.Contains(stderr.String(), "event log") {
				t.Errorf("stderr does not name the event log:\n%s", stderr.String())
			}
			if strings.Contains(stderr.String(), `"msg":"listening"`) {
				t.Errorf("the server listened without its log:\n%s", stderr.String())
			}
		})
	}
}

// Cluster mode keeps its log in Postgres: --data-dir is refused there.
func TestRunServerClusterRefusesDataDir(t *testing.T) {
	path := clusterSettings(t, "https://id.example.test")
	var stdout, stderr bytes.Buffer
	args := []string{"server", "--config", path, "--data-dir", t.TempDir()}
	if code := Run(t.Context(), args, "dev", &stdout, &stderr); code != 2 {
		t.Errorf("exit %d, want 2:\n%s", code, stderr.String())
	}
	if !strings.Contains(stderr.String(), "--data-dir") {
		t.Errorf("stderr does not name --data-dir:\n%s", stderr.String())
	}
}
