//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// The load program runs for hours before a release; for a few seconds here,
// so that it still works then: every kind of call is made, none fails, and
// the report has them. Its limits on time and memory are not for a shared
// machine, so they are set aside.
func TestE2ELoadProgram(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	load := filepath.Join(dir, "load")
	if out, err := exec.CommandContext(context.Background(), "go", "build", "-o", load, "../load").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	targets := filepath.Join(dir, "targets.json")
	if err := os.WriteFile(targets, []byte(`{"about": "a try-out", "peak": {"agents": 4, "leases_per_agent_hour": 2400, "blockers_per_lease": 1},
		"safety": 1, "duration": "12s", "customers": 2, "machines": 1, "errors_per_million": 0, "memory_mb": 4096, "growth_mb_per_hour": 1, "growth_after": "1h",
		"p99_ms": {"register": 60000, "heartbeat": 60000, "request_lease": 60000, "release": 60000, "raise_blocker": 60000, "answer_blocker": 60000, "answer_arrives": 60000}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, args := range map[string][]string{"cluster": nil, "local": {"-local"}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if name == "cluster" && os.Getenv(testDSNEnv) == "" {
				t.Skipf("%s is not set", testDSNEnv)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()
			cmd := exec.CommandContext(ctx, load, append([]string{"-binary", binary, "-targets", targets}, args...)...)
			cmd.Stderr = os.Stderr
			out, err := cmd.Output()
			var r struct {
				Agents     int
				Operations map[string]struct{ Calls int }
				Memory     map[string]any
			}
			if jerr := json.Unmarshal(out, &r); err != nil || jerr != nil {
				t.Fatalf("%v, %v\n%s", err, jerr, out)
			}
			if brokers := map[string]int{"cluster": 2, "local": 1}[name]; r.Agents != 4 || len(r.Memory) != brokers || r.Operations["answer_arrives"].Calls == 0 {
				t.Errorf("the report:\n%s", out)
			}
		})
	}
}
