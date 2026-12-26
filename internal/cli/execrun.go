package cli

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/plugins"
	"github.com/marcelomatao/dispatchyard/internal/stepsign"
	mcptransport "github.com/marcelomatao/dispatchyard/internal/transport/mcp"
)

// maxRunLine bounds one line of a run's answer: a chunk of output, in
// base64, and its framing.
const maxRunLine = 1 << 20

// notRun is a refusal the broker gave before it started the lease.
type notRun struct{ error }

func (n notRun) Unwrap() error { return n.error }

// runIdle is how long the broker's answer may go without a line: four
// keep-alives.
const runIdle = time.Minute

// idleReader cancels the call when no byte comes for idle.
type idleReader struct {
	r      io.Reader
	idle   time.Duration
	cancel context.CancelFunc
}

func (i *idleReader) Read(p []byte) (int, error) {
	t := time.AfterFunc(i.idle, i.cancel)
	n, err := i.r.Read(p)
	t.Stop()
	return n, err
}

// signals are the exit codes, past 128, of the signals a step most often
// ends by, as a shell reports them.
var signals = map[string]int{"HUP": 1, "INT": 2, "QUIT": 3, "ABRT": 6, "KILL": 9, "SEGV": 11, "PIPE": 13, "ALRM": 14, "TERM": 15}

// sendStep posts lease id's step, argv, signed for machine when there is a
// key to sign it with.
func (o brokerOptions) sendStep(ctx context.Context, client *http.Client, base, token, id, machine string, argv []string) (*http.Response, error) {
	send := mcptransport.LeaseRunRequest{LeaseID: id, Argv: argv}
	if o.stepKey != "" {
		key, err := plugins.LoadKey(o.stepKey)
		if err != nil {
			return nil, fmt.Errorf("read --step-key: %w", err)
		}
		s := stepsign.Sign(key, stepsign.Step{Lease: id, Machine: machine, Argv: argv}, time.Now())
		send.Machine, send.SignedAt, send.Signature = machine, s.At.UnixNano(), s.Sig
	}
	body, err := json.Marshal(send)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+mcptransport.LeaseRunPath, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := client.Do(req) //nolint:gosec // the broker the caller named
	if err != nil {
		return nil, fmt.Errorf("send lease %s's step to the broker: %w", id, err)
	}
	return resp, nil
}

// runOnBroker sends lease id's step, argv, to the broker, which runs it on
// the lease's machine through that machine's runner, writes what the step
// writes to stdout and stderr, and returns the step's exit code: its own,
// or 128 and its signal's number. An error means the step's end is not
// known.
func runOnBroker(ctx context.Context, o brokerOptions, id string, argv []string, stdout, stderr io.Writer) (int, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	client, base, token, err := o.client()
	if err != nil {
		return 0, err
	}
	// The step may run for hours: only the call's context ends it. The
	// broker answers within a minute, and writes a line at least every
	// keep-alive while the step runs, so a broker that goes quiet ends it.
	client.Timeout = 0
	if tr, ok := client.Transport.(*http.Transport); ok {
		tr.ResponseHeaderTimeout = time.Minute
	}
	resp, err := o.sendStep(ctx, client, base, token, id, "", argv)
	if err == nil && resp.StatusCode == http.StatusConflict && o.stepKey != "" && resp.Header.Get(mcptransport.MachineHeader) != "" {
		// The broker said which machine the lease holds: sign for that one,
		// once, so there is one signature that a runner takes.
		_ = resp.Body.Close()
		resp, err = o.sendStep(ctx, client, base, token, id, resp.Header.Get(mcptransport.MachineHeader), argv)
	}
	if err != nil {
		return 0, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		line, _, _ := bytes.Cut(bytes.TrimSpace(b), []byte("\n"))
		err := fmt.Errorf("the broker did not run lease %s's step: %s: %s", id, resp.Status, cleanLine(string(line)))
		if resp.StatusCode < http.StatusInternalServerError {
			// Refused before the lease was started.
			err = notRun{err}
		}
		return 0, err
	}
	sc := bufio.NewScanner(&idleReader{r: resp.Body, idle: runIdle, cancel: cancel})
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
			if _, err := w.Write(l.Output.Data); err != nil {
				return 0, fmt.Errorf("write the step's output: %w", err)
			}
		case l.Exited != nil:
			if l.Exited.Signal == "" {
				if l.Exited.Code < 0 || l.Exited.Code > 255 {
					return 1, nil
				}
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
