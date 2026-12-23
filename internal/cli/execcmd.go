package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"syscall"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/node"
)

const execUsage = `usage: dispatchyard exec --lease ID [--socket PATH] -- COMMAND [ARGS...]

Run a leased step under its lease's memory cap. It asks the node agent on
this machine, on its socket, to cap this process under lease ID, which
must be granted on this machine, then becomes COMMAND: the step and all
it starts are held at the cap, and the agent records the most memory
they used once they end. Without the cap, nothing runs.

Flags:
`

// defaultNodeSocket is where the node agent's socket is by default.
const defaultNodeSocket = "/run/dispatchyard/node.sock"

// runExec runs exec. It returns only when the step did not start.
func runExec(ctx context.Context, args []string, stderr io.Writer) int {
	fs := flag.NewFlagSet("dispatchyard exec", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		printf(stderr, "%s", execUsage)
		fs.PrintDefaults()
	}
	id := fs.String("lease", "", "the `id` of the step's lease, granted on this machine")
	socket := fs.String("socket", defaultNodeSocket, "the node agent's socket `path`")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	switch {
	case *id == "":
		printf(stderr, "dispatchyard exec: name the step's lease with --lease\n\n")
	case fs.NArg() == 0:
		printf(stderr, "dispatchyard exec: give the command after --\n\n")
	default:
		path, err := exec.LookPath(fs.Arg(0))
		if err != nil {
			printf(stderr, "dispatchyard exec: %v\n", err)
			return 127
		}
		if _, err := askCap(ctx, *socket, *id); err != nil {
			printf(stderr, "dispatchyard exec: %v\n", err)
			return 1
		}
		// The process is in the step's cgroup now; the step replaces it.
		err = syscall.Exec(path, fs.Args(), os.Environ()) //nolint:gosec // the command its caller asked to run
		printf(stderr, "dispatchyard exec: %v\n", err)
		return 126
	}
	fs.Usage()
	return 2
}

// askCap asks the node agent on socket to cap this process under lease
// id, and returns the cap.
func askCap(ctx context.Context, socket, id string) (uint64, error) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	var d net.Dialer
	conn, err := d.DialContext(ctx, "unix", socket)
	if err != nil {
		return 0, fmt.Errorf("reach the node agent: %w", err)
	}
	defer func() { _ = conn.Close() }()
	if dl, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(dl)
	}
	if err := json.NewEncoder(conn).Encode(node.CapRequest{Lease: id}); err != nil {
		return 0, fmt.Errorf("ask the node agent: %w", err)
	}
	var a node.CapAnswer
	if err := json.NewDecoder(io.LimitReader(conn, 64<<10)).Decode(&a); err != nil {
		return 0, fmt.Errorf("read the node agent's answer: %w", err)
	}
	if a.Error != "" {
		return 0, fmt.Errorf("the node agent did not cap the step: %s", a.Error)
	}
	return a.MemoryBytes, nil
}
