package mcptransport

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	runnerv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/plugin/runner/v1"
	"github.com/marcelomatao/dispatchyard/internal/lease"
	"github.com/marcelomatao/dispatchyard/internal/steprun"
	"github.com/marcelomatao/dispatchyard/internal/stepsign"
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

// holdsMachine is HoldsHeader's word where a runner runs steps, or empty.
func holdsMachine(runs bool) string {
	if runs {
		return "machine"
	}
	return ""
}

// MachineHeader is the header that, on a 409 answer to LeaseRunPath, names the
// machine the lease holds, for a signed step whose signature must name it.
const MachineHeader = "Dispatchyard-Lease-Machine"

// maxArgv bounds a step's command line.
const maxArgv = 64 << 10

// maxRunChunk bounds the output one line of the answer carries.
const maxRunChunk = 64 << 10

// keepAlive is how often an empty line is written while a step runs.
var keepAlive = 15 * time.Second

// Stepper runs leased steps through runners: steprun.Service.
type Stepper interface {
	Run(ctx context.Context, h lease.Holder, id string, step steprun.Step, send func(*runnerv1.RunEvent) error) error
}

// LeaseRunRequest is what a POST to LeaseRunPath carries.
type LeaseRunRequest struct {
	LeaseID string   `json:"lease_id"`
	Argv    []string `json:"argv"`
	// Machine is the machine the step is signed for: when it is not the one
	// the lease holds, the answer is 409 with that one in MachineHeader.
	Machine string `json:"machine,omitempty"`
	// SignedAt and Signature are the agent's signature of the step, for a
	// runner that needs one: when it was made, in nanoseconds since 1970,
	// and the Ed25519 signature. The broker passes them on unchecked.
	SignedAt  int64  `json:"signed_at,omitempty"`
	Signature []byte `json:"signature,omitempty"`
}

func (r LeaseRunRequest) step() steprun.Step {
	s := steprun.Step{Argv: r.Argv, Machine: r.Machine}
	if len(r.Signature) > 0 {
		s.Signature = stepsign.Signature{At: time.Unix(0, r.SignedAt), Sig: r.Signature}
	}
	return s
}

// RunLine is one line of the answer: one of its fields, or none on a
// line that only keeps the answer open.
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
		// Writes come from the run and from the keep-alive: one at a time.
		var mu sync.Mutex
		enc := json.NewEncoder(w)
		began := false
		write := func(l RunLine) error {
			if !began {
				began = true
				w.Header().Set("Content-Type", "application/x-ndjson")
				w.Header().Set("Cache-Control", "no-store")
				w.WriteHeader(http.StatusOK)
			}
			if err := enc.Encode(l); err != nil {
				return err
			}
			if err := rc.Flush(); err != nil && !errors.Is(err, http.ErrNotSupported) {
				return err
			}
			return nil
		}
		send := func(e *runnerv1.RunEvent) error {
			mu.Lock()
			defer mu.Unlock()
			l := runLine(e)
			// No line is over maxRunChunk of output, whatever the runner sent.
			for l.Output != nil && len(l.Output.Data) > maxRunChunk {
				head := RunLine{Output: &RunOutput{Stream: l.Output.Stream, Data: l.Output.Data[:maxRunChunk]}}
				if err := write(head); err != nil {
					return err
				}
				l.Output.Data = l.Output.Data[maxRunChunk:]
			}
			return write(l)
		}
		// An empty line now and then keeps the answer open through
		// proxies while the step writes nothing, and opens it while the
		// runner makes the step ready.
		alive := make(chan struct{})
		var keeping sync.WaitGroup
		keeping.Go(func() {
			t := time.NewTicker(keepAlive)
			defer t.Stop()
			for {
				select {
				case <-alive:
					return
				case <-t.C:
					mu.Lock()
					_ = write(RunLine{})
					mu.Unlock()
				}
			}
		})
		err := s.Run(r.Context(), lease.Holder{Customer: c.Customer, Agent: c.Agent, Owner: c.Owner}, in.LeaseID, in.step(), send)
		close(alive)
		keeping.Wait()
		other, notForIt := errors.AsType[*steprun.OtherMachineError](err)
		switch {
		case err == nil:
		case r.Context().Err() != nil:
			// The caller went away: the run was cancelled, so the step was
			// stopped. There is no one to answer.
			log.InfoContext(r.Context(), "leases: a step's caller went away", "lease_id", in.LeaseID)
		case began:
			log.WarnContext(r.Context(), "leases: a step sent to a runner ended without its end", "lease_id", in.LeaseID, "err", err)
			_ = enc.Encode(RunLine{Error: "the runner did not say how the step ended; it may still run on its machine"})
		case errors.Is(err, lease.ErrNoLease):
			http.Error(w, "no lease "+in.LeaseID+" of this agent", http.StatusNotFound)
		case notForIt:
			w.Header().Set(MachineHeader, other.Machine)
			http.Error(w, "the step's signature does not name the machine its lease holds, "+other.Machine, http.StatusConflict)
		case errors.Is(err, steprun.ErrNoRunner):
			http.Error(w, "lease "+in.LeaseID+"'s machine has no runner: run its step on that machine, with dispatchyard exec and no broker",
				http.StatusConflict)
		case errors.Is(err, lease.ErrMove):
			http.Error(w, err.Error(), http.StatusConflict)
		case errors.Is(err, steprun.ErrRunner) && status.Code(err) == codes.PermissionDenied:
			log.WarnContext(r.Context(), "leases: a runner refused a step's signature", "lease_id", in.LeaseID, "err", err)
			http.Error(w, "the runner did not run the step, which is not signed as it needs: sign it with exec's --step-key and a key the runner trusts; "+
				"the lease is running, so release it", http.StatusServiceUnavailable)
		case errors.Is(err, steprun.ErrRunner):
			log.WarnContext(r.Context(), "leases: the runner did not run a step", "lease_id", in.LeaseID, "err", err)
			http.Error(w, "the runner did not run the step; the lease is running, so release it", http.StatusServiceUnavailable)
		default:
			log.ErrorContext(r.Context(), "leases: run a step", "lease_id", in.LeaseID, "err", err)
			http.Error(w, "internal error", http.StatusInternalServerError)
		}
	})
}
