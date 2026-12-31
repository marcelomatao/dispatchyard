// Command load runs many agents against a real broker for as long as it is
// told, and says whether the broker kept its targets (plan task P5-09):
//
//	go run ./test/load -targets test/load/targets.json -duration 1h
//
// It starts the brokers itself, from the binary -binary names or one it
// builds, on the Postgres DISPATCHYARD_TEST_POSTGRES_DSN names: two of them
// behind fakes of the sign-in provider and the agents' authorization
// server. With -local it starts one local-mode broker on SQLite instead.
// Agents register, heartbeat, take and release leases, and raise blockers
// that people answer over the admin API; each answer is checked by the SDK.
// See docs in test/load/README.md.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	os.Exit(run(ctx, os.Args[1:], os.Stdout, os.Stderr))
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("load", flag.ContinueOnError)
	fs.SetOutput(stderr)
	targetsFile := fs.String("targets", "test/load/targets.json", "the `file` with the load and what the broker must keep to")
	duration := fs.Duration("duration", 0, "how long to run (default the targets' own)")
	binary := fs.String("binary", "", "the dispatchyard `program` to test (default: built from ./cmd/dispatchyard)")
	localMode := fs.Bool("local", false, "test one local-mode broker on SQLite, not a cluster on Postgres")
	out := fs.String("out", "", "write the report as JSON to this `file` too")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	fail := func(err error) int {
		_, _ = fmt.Fprintln(stderr, "load:", err)
		return 2
	}
	t, err := readTargets(*targetsFile)
	if err != nil {
		return fail(err)
	}
	if *duration > 0 {
		t.Duration = duration.String()
	}
	dir, err := os.MkdirTemp("", "dyload") // short, as a socket's path is
	if err != nil {
		return fail(err)
	}
	defer func() { _ = os.RemoveAll(dir) }()
	if *binary == "" {
		*binary = filepath.Join(dir, "dispatchyard")
		if b, err := exec.CommandContext(ctx, "go", "build", "-o", *binary, "./cmd/dispatchyard").CombinedOutput(); err != nil { //nolint:gosec // fixed arguments
			return fail(fmt.Errorf("build the broker: %w\n%s", err, b))
		}
	}
	start := startCluster
	if *localMode {
		start = startLocal
	}
	y, err := start(ctx, dir, *binary, t)
	if err != nil {
		return fail(err)
	}
	y.disk = dir
	_, _ = fmt.Fprintf(stderr, "load: %d agents for %s on %s\n", t.agents(), t.Duration, y.what)
	r := drive(ctx, y, t, func(line string) { _, _ = fmt.Fprintln(stderr, line) })
	if err := y.stop(); err != nil {
		r.Failures = append(r.Failures, err.Error())
	}
	r.judge(t)
	b, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return fail(err)
	}
	if *out != "" {
		if err := os.WriteFile(*out, append(b, '\n'), 0o600); err != nil {
			return fail(err)
		}
	}
	_, _ = fmt.Fprintf(stdout, "%s\n", b)
	if len(r.Failures) > 0 {
		return 1
	}
	return 0
}

// timeFormat is how the report writes a time.
const timeFormat = time.RFC3339
