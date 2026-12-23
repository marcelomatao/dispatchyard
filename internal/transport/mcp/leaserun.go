package mcptransport

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"time"

	runnerv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/plugin/runner/v1"
	"github.com/marcelomatao/dispatchyard/internal/lease"
	"github.com/marcelomatao/dispatchyard/internal/steprun"
)

// LeaseRunPath is where an agent's own process sends a step to the
// broker, to run on its lease's machine through that machine's runner:
// POST with LeaseRunRequest. The answer streams RunLines, one JSON object
// a line, until the step ends. It is not an MCP tool, as LeaseStartPath
// is not. Version 1; a change that is not backward compatible gets a new
// path.
const LeaseRunPath = "/leases/v1/run"

// HoldsHeader is the header that, on a 409 answer to LeaseStartPath, says what the lease
// holds: "machine" sends its step to LeaseRunPath instead.
const HoldsHeader = "Dispatchyard-Lease-Holds"

// maxArgv bounds a step's command line.
const maxArgv = 64 << 10

// Stepper runs leased steps through runners: steprun.Service.
type Stepper interface {
	Run(ctx context.Context, h lease.Holder, id string, argv []string, send func(*runnerv1.RunEvent) error) error
}

// LeaseRunRequest is what a POST to LeaseRunPath carries.
type LeaseRunRequest struct {
	LeaseID string   `json:"lease_id"`
	Argv    []string `json:"argv"`
}

// RunLine is one line of the answer: one of its fields.
type RunLine struct {
	// Started: the step started, capped, as Unit on its machine.
	Started *RunStarted `json:"started,omitempty"`
	// Output: what the step wrote, on Stream "stdout" or "stderr".
	Output *RunOutput `json:"output,omitempty"`
	// Exited: how the step ended; the last line.
	Exited *RunExited `json:"exited,omitempty"`
	// Error: why the run ended without Exited; the step may still run.
	Error string `json:"error,omitempty"`
}

// RunStarted is the runner's word that the step started.
type RunStarted struct {
	Unit string `json:"unit"`
}

// RunOutput is what the step wrote.
type RunOutput struct {
	Stream string `json:"stream"`
	Data   []byte `json:"data"`
}

// RunExited is how the step ended.
type RunExited struct {
	Code   int32  `json:"code"`
	Signal string `json:"signal,omitempty"`
}

func runLine(e *runnerv1.RunEvent) RunLine {
	switch {
	case e.GetStarted() != nil:
		return RunLine{Started: &RunStarted{Unit: e.GetStarted().GetUnit()}}
	case e.GetOutput() != nil:
		stream := "stdout"
		if e.GetOutput().GetStream() == runnerv1.Stream_STREAM_STDERR {
			stream = "stderr"
		}
		return RunLine{Output: &RunOutput{Stream: stream, Data: e.GetOutput().GetData()}}
	case e.GetExited() != nil:
		return RunLine{Exited: &RunExited{Code: e.GetExited().GetCode(), Signal: e.GetExited().GetSignal()}}
	}
	return RunLine{}
}

// leaseRunHandler runs the step a request sends, for the caller callerOf
// finds, which a wrapping handler has checked, and streams it back.
func leaseRunHandler(s Stepper, log *slog.Logger, callerOf func(*http.Request) (Caller, bool)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, ok := callerOf(r)
		if !ok {
			refuse(w, "no checked caller")
			return
		}
		var in LeaseRunRequest
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxArgv))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&in); err != nil || !leaseIDPattern.MatchString(in.LeaseID) || len(in.Argv) == 0 || in.Argv[0] == "" {
			http.Error(w, `bad request: send {"lease_id": "...", "argv": ["program", ...]}`, http.StatusBadRequest)
			return
		}
		rc := http.NewResponseController(w)
		// The step may run for hours: lift the server's write deadline.
		if err := rc.SetWriteDeadline(time.Time{}); err != nil && !errors.Is(err, http.ErrNotSupported) {
			log.WarnContext(r.Context(), "leases: lift the write deadline", "err", err)
		}
		enc := json.NewEncoder(w)
		began := false
		send := func(e *runnerv1.RunEvent) error {
			if !began {
				began = true
				w.Header().Set("Content-Type", "application/x-ndjson")
				w.Header().Set("Cache-Control", "no-store")
				w.WriteHeader(http.StatusOK)
			}
			if err := enc.Encode(runLine(e)); err != nil {
				return err
			}
			if err := rc.Flush(); err != nil && !errors.Is(err, http.ErrNotSupported) {
				return err
			}
			return nil
		}
		err := s.Run(r.Context(), lease.Holder{Customer: c.Customer, Agent: c.Agent, Owner: c.Owner}, in.LeaseID, in.Argv, send)
		switch {
		case err == nil:
		case began:
			log.WarnContext(r.Context(), "leases: a step sent to a runner ended without its end", "lease_id", in.LeaseID, "err", err)
			_ = enc.Encode(RunLine{Error: "the runner did not say how the step ended; it may still run on its machine"})
		case errors.Is(err, lease.ErrNoLease):
			http.Error(w, "no lease "+in.LeaseID+" of this agent", http.StatusNotFound)
		case errors.Is(err, steprun.ErrNoRunner):
			http.Error(w, "lease "+in.LeaseID+"'s machine has no runner: run its step on that machine, with dispatchyard exec and no broker",
				http.StatusConflict)
		case errors.Is(err, lease.ErrMove):
			http.Error(w, err.Error(), http.StatusConflict)
		case errors.Is(err, steprun.ErrRunner):
			log.WarnContext(r.Context(), "leases: the runner did not run a step", "lease_id", in.LeaseID, "err", err)
			http.Error(w, "the runner did not run the step; the lease is running, so release it", http.StatusServiceUnavailable)
		default:
			log.ErrorContext(r.Context(), "leases: run a step", "lease_id", in.LeaseID, "err", err)
			http.Error(w, "internal error", http.StatusInternalServerError)
		}
	})
}
