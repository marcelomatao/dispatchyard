package cli

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"

	mcptransport "github.com/marcelomatao/dispatchyard/internal/transport/mcp"
)

// maxRunLine bounds one line of a run's answer: a chunk of output, in
// base64, and its framing.
const maxRunLine = 1 << 20

// signals are the exit codes, past 128, of the signals a step most often
// ends by, as a shell reports them.
var signals = map[string]int{"HUP": 1, "INT": 2, "QUIT": 3, "ABRT": 6, "KILL": 9, "SEGV": 11, "PIPE": 13, "ALRM": 14, "TERM": 15}

// runOnBroker sends lease id's step, argv, to the broker, which runs it on
// the lease's machine through that machine's runner, writes what the step
// writes to stdout and stderr, and returns the step's exit code: its own,
// or 128 and its signal's number. An error means the step's end is not
// known.
func runOnBroker(ctx context.Context, o brokerOptions, id string, argv []string, stdout, stderr io.Writer) (int, error) {
	client, base, token, err := o.client()
	if err != nil {
		return 0, err
	}
	// The step may run for hours: only the call's context ends it.
	client.Timeout = 0
	body, err := json.Marshal(mcptransport.LeaseRunRequest{LeaseID: id, Argv: argv})
	if err != nil {
		return 0, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+mcptransport.LeaseRunPath, bytes.NewReader(body))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := client.Do(req) //nolint:gosec // the broker the caller named
	if err != nil {
		return 0, fmt.Errorf("send lease %s's step to the broker: %w", id, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		line, _, _ := bytes.Cut(bytes.TrimSpace(b), []byte("\n"))
		return 0, fmt.Errorf("the broker did not run lease %s's step: %s: %s", id, resp.Status, cleanLine(string(line)))
	}
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 64<<10), maxRunLine)
	for sc.Scan() {
		var l mcptransport.RunLine
		if err := json.Unmarshal(sc.Bytes(), &l); err != nil {
			return 0, fmt.Errorf("read the broker's answer: %w", err)
		}
		switch {
		case l.Output != nil:
			w := stdout
			if l.Output.Stream == "stderr" {
				w = stderr
			}
			if _, err := w.Write(l.Output.Data); err != nil && !errors.Is(err, io.ErrShortWrite) {
				return 0, fmt.Errorf("write the step's output: %w", err)
			}
		case l.Exited != nil:
			if l.Exited.Signal == "" {
				return int(l.Exited.Code), nil
			}
			if n, ok := signals[l.Exited.Signal]; ok {
				return 128 + n, nil
			}
			return 128, nil
		case l.Error != "":
			return 0, fmt.Errorf("lease %s's step: %s", id, cleanLine(l.Error))
		}
	}
	if err := sc.Err(); err != nil {
		return 0, fmt.Errorf("lease %s's step: the broker's answer broke off: %w; it may still run on its machine", id, err)
	}
	return 0, fmt.Errorf("lease %s's step: the broker's answer ended before the step did; it may still run on its machine", id)
}
