package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os/exec"
	"strconv"
	"time"

	mcptransport "github.com/marcelomatao/dispatchyard/internal/transport/mcp"
)

// errHoldsHere is the broker's word that a lease holds the computer the
// broker runs on, where no node agent starts its step.
var errHoldsHere = errors.New("the lease holds the broker's own computer: start its step with no --key-env and no --vault")

// startHere asks the broker to start lease id on its own computer, which is
// this one, and returns the memory its step is to be held at.
func startHere(ctx context.Context, o brokerOptions, id, token string) (uint64, error) {
	client, base, _, err := o.client()
	if err != nil {
		return 0, err
	}
	body, err := json.Marshal(mcptransport.StartHereRequest{LeaseID: id, StartToken: token})
	if err != nil {
		return 0, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+mcptransport.StartHerePath, bytes.NewReader(body))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	var out mcptransport.StartedHere
	if err := doJSON(client, req, &out); err != nil {
		return 0, fmt.Errorf("the broker did not start lease %s: %w", id, err)
	}
	return out.MemoryBytes, nil
}

// hold returns the program and arguments that run argv, the program at
// path, held at memory bytes: in a scope of the user's own systemd, where
// there is one. Elsewhere it returns them as they are, and says so.
func hold(ctx context.Context, id string, memory uint64, path string, argv []string, stderr io.Writer) (string, []string) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	run, err := exec.LookPath("systemd-run")
	if err == nil && memory > 0 {
		scope := []string{"--user", "--scope", "--quiet", "--collect", "--property=MemoryHigh=" + strconv.FormatUint(memory, 10)}
		// A user's systemd may not run, as in a container: try first.
		if err = exec.CommandContext(ctx, run, append(scope, "--", "true")...).Run(); err == nil { //nolint:gosec // fixed arguments
			return run, append(append([]string{run}, scope...), append([]string{"--", path}, argv[1:]...)...)
		}
	}
	printf(stderr, "dispatchyard exec: nothing here can hold the step of lease %s at its %d MiB, so it runs unheld\n", id, memory>>20)
	return path, argv
}
