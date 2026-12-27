package node

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/identity/machine"
	"github.com/marcelomatao/dispatchyard/internal/lease"
)

// The routes a node agent starts a lease's step on and records its peak
// on; {id} is the lease.
const (
	StartPath = "/machines/v1/leases/{id}/start"
	PeakPath  = "/machines/v1/leases/{id}/peak"
)

// PodsPath is where a node agent on Kubernetes reads the pods of the
// leases running on its node, which it holds at their memory: GET, and
// the answer is Pods.
const PodsPath = "/machines/v1/pods"

// Pods is the answer at PodsPath.
type Pods struct {
	Pods []lease.PodHeld `json:"pods"`
}

// Start is the body of a start.
type Start struct {
	// StartToken is the lease's start token, which the step's process
	// showed the node agent; empty for a lease requested without one.
	StartToken string `json:"start_token,omitempty"`
}

// Cap is the answer to a start: the memory the step is held at, in bytes,
// the room admission held for it.
type Cap struct {
	MemoryBytes uint64 `json:"memory_bytes"`
}

// Peak is the body of a peak: the most memory the step used, in bytes.
type Peak struct {
	MemoryBytes uint64 `json:"memory_bytes"`
	// WithoutCaches says that MemoryBytes leaves out the file caches the
	// kernel can take back. Brokers older than it refuse a peak that has it.
	WithoutCaches bool `json:"without_caches,omitempty"`
}

// Leases is what the routes use of *lease.Service.
type Leases interface {
	StartOn(ctx context.Context, c eventlog.CustomerID, machine, id, token string) (lease.Lease, lease.Amounts, error)
	Measured(ctx context.Context, c eventlog.CustomerID, machine, id string, peak uint64) error
	MeasuredUse(ctx context.Context, c eventlog.CustomerID, machine, id string, peak uint64) error
}

// PodLeases is what PodsHandler uses of *lease.Service.
type PodLeases interface {
	PodsOn(ctx context.Context, c eventlog.CustomerID, machine string) ([]lease.PodHeld, error)
}

// PodsHandler serves PodsPath for machines whose certificates ca checks
// as of clock: each node reads its own running leases' pods only.
func PodsHandler(ca *machine.CA, clock func() time.Time, leases PodLeases) http.Handler {
	if clock == nil {
		clock = time.Now
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+PodsPath, func(w http.ResponseWriter, r *http.Request) {
		c, name, ok := authenticate(w, r, ca, clock)
		if !ok {
			return
		}
		pods, err := leases.PodsOn(r.Context(), c, name)
		if err != nil {
			fail(w, http.StatusInternalServerError, "the pods were not read")
			return
		}
		if pods == nil {
			pods = []lease.PodHeld{}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(Pods{Pods: pods})
	})
	return mux
}

// LeasesHandler serves StartPath and PeakPath for machines whose
// certificates ca checks as of clock: a machine starts only the leases
// granted on it, and records each one's peak once. A lease of another
// machine, or of none, is not found.
func LeasesHandler(ca *machine.CA, clock func() time.Time, leases Leases) http.Handler {
	if clock == nil {
		clock = time.Now
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST "+StartPath, func(w http.ResponseWriter, r *http.Request) {
		c, name, ok := authenticate(w, r, ca, clock)
		if !ok {
			return
		}
		var in Start
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxReport))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&in); err != nil && !errors.Is(err, io.EOF) {
			fail(w, http.StatusBadRequest, "the body is not a start")
			return
		}
		_, limit, err := leases.StartOn(r.Context(), c, name, r.PathValue("id"), in.StartToken)
		if !leaseOK(w, err) {
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(Cap{MemoryBytes: limit.MemoryBytes})
	})
	mux.HandleFunc("POST "+PeakPath, func(w http.ResponseWriter, r *http.Request) {
		c, name, ok := authenticate(w, r, ca, clock)
		if !ok {
			return
		}
		var in Peak
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxReport))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&in); err != nil {
			fail(w, http.StatusBadRequest, "the body is not a peak")
			return
		}
		record := leases.Measured
		if in.WithoutCaches {
			record = leases.MeasuredUse
		}
		if leaseOK(w, record(r.Context(), c, name, r.PathValue("id"), in.MemoryBytes)) {
			w.WriteHeader(http.StatusNoContent)
		}
	})
	return mux
}

// leaseOK reports whether err is nil, or answers with what it means.
func leaseOK(w http.ResponseWriter, err error) bool {
	switch {
	case err == nil:
		return true
	case errors.Is(err, lease.ErrNoLease):
		fail(w, http.StatusNotFound, "no such lease on this machine")
	case errors.Is(err, lease.ErrMove):
		fail(w, http.StatusConflict, err.Error())
	case errors.Is(err, lease.ErrStartToken):
		fail(w, http.StatusForbidden, "the step did not show its lease's start token")
	default:
		fail(w, http.StatusInternalServerError, "the lease was not changed")
	}
	return false
}
