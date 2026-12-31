package node

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/identity/machine"
	"github.com/marcelomatao/dispatchyard/internal/resource"
)

// ReportPath is the route a node agent reports its machine's room on.
const ReportPath = "/machines/v1/report"

// maxReport bounds a report: a machine has a few cards at most, and
// resource.MaxSteps steps.
const maxReport = 64 << 10

// Report is a machine's room as its node agent measured it. The machine it
// is about is the one its certificate names, never the body.
type Report struct {
	Memory resource.Amount `json:"memory"`
	Disk   resource.Amount `json:"disk"`
	CPU    resource.Amount `json:"cpu_millis"`
	GPUs   []resource.GPU  `json:"gpus"`
	// Steps is the memory of the leased steps the agent holds. Brokers
	// older than it refuse a report that has it.
	Steps []resource.StepUse `json:"steps,omitempty"`
}

// Reporter is what the route uses of *resource.Service.
type Reporter interface {
	ReportMachine(ctx context.Context, c eventlog.CustomerID, actor string, m resource.Machine) error
}

// ReportHandler serves ReportPath: it records the report a machine posts,
// over mutual TLS, as the room of the machine its certificate names, in
// its customer's log, by "machine:NAME". A certificate ca does not check
// as of clock is refused, as is a report that cannot be true.
func ReportHandler(ca *machine.CA, clock func() time.Time, to Reporter) http.Handler {
	if clock == nil {
		clock = time.Now
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST "+ReportPath, func(w http.ResponseWriter, r *http.Request) {
		c, name, ok := authenticate(w, r, ca, clock)
		if !ok {
			return
		}
		var in Report
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxReport))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&in); err != nil {
			fail(w, http.StatusBadRequest, "the body is not a report")
			return
		}
		err := to.ReportMachine(r.Context(), c, "machine:"+name, resource.Machine{
			Name: name, Memory: in.Memory, Disk: in.Disk, CPU: in.CPU, GPUs: in.GPUs, Steps: in.Steps,
		})
		switch {
		case errors.Is(err, resource.ErrInvalid):
			fail(w, http.StatusBadRequest, err.Error())
		case err != nil:
			fail(w, http.StatusInternalServerError, "the report was not recorded")
		default:
			w.WriteHeader(http.StatusNoContent)
		}
	})
	return mux
}

// authenticate returns the customer and the name of the machine whose
// certificate r presents over mutual TLS, checked by ca as of clock, or
// answers r itself and returns false.
func authenticate(w http.ResponseWriter, r *http.Request, ca *machine.CA, clock func() time.Time,
) (eventlog.CustomerID, string, bool) {
	if r.TLS == nil || len(r.TLS.PeerCertificates) == 0 {
		fail(w, http.StatusUnauthorized, "this route needs the machine's certificate over mutual TLS")
		return "", "", false
	}
	id, err := ca.Verify(r.TLS.PeerCertificates, clock())
	if err == nil {
		var c eventlog.CustomerID
		var name string
		if c, name, err = machine.Parse(ca.TrustDomain(), id); err == nil {
			return c, name, true
		}
	}
	fail(w, http.StatusUnauthorized, err.Error())
	return "", "", false
}

func fail(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": msg})
}
