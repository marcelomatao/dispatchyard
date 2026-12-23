package node

import (
	"context"
	"encoding/json"
	"errors"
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

// Cap is the answer to a start: the memory the step is held at, in bytes,
// the room admission held for it.
type Cap struct {
	MemoryBytes uint64 `json:"memory_bytes"`
}

// Peak is the body of a peak: the most memory the step used, in bytes.
type Peak struct {
	MemoryBytes uint64 `json:"memory_bytes"`
}

// Leases is what the routes use of *lease.Service.
type Leases interface {
	StartOn(ctx context.Context, c eventlog.CustomerID, machine, id string) (lease.Lease, lease.Amounts, error)
	Measured(ctx context.Context, c eventlog.CustomerID, machine, id string, peak uint64) error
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
		_, limit, err := leases.StartOn(r.Context(), c, name, r.PathValue("id"))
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
		if leaseOK(w, leases.Measured(r.Context(), c, name, r.PathValue("id"), in.MemoryBytes)) {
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
	default:
		fail(w, http.StatusInternalServerError, "the lease was not changed")
	}
	return false
}
