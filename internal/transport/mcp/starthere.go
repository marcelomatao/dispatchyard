package mcptransport

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/lease"
)

// StartHerePath is where a step's own process starts its lease on the
// computer that a local broker runs on, with no node agent: POST with
// StartHereRequest; the answer is StartedHere. It is served on the socket
// alone. Version 1; a change that is not backward compatible gets a new
// path.
const StartHerePath = "/leases/v1/start-here"

// HoldsHere is HoldsHeader's word for a lease on the broker's own computer.
const HoldsHere = "this-machine"

// HereOptions are for the leases on the computer the broker runs on.
type HereOptions struct {
	// Machine is that computer's name in the log.
	Machine string
	// Leases starts them: *lease.Service.
	Leases interface {
		StartOn(ctx context.Context, c eventlog.CustomerID, machine, id, token string) (lease.Lease, lease.Amounts, error)
	}
}

// StartHereRequest is what a POST to StartHerePath carries: the lease, and
// its start token if request_lease gave it one.
type StartHereRequest struct {
	LeaseID    string `json:"lease_id"`
	StartToken string `json:"start_token,omitempty"`
}

// StartedHere is the answer: the lease, now running, and the memory that
// its step is to be held at, in bytes.
type StartedHere struct {
	LeaseID     string `json:"lease_id"`
	State       string `json:"state"`
	MemoryBytes uint64 `json:"memory_bytes"`
}

func startHereHandler(o *HereOptions, log *slog.Logger, callerOf func(*http.Request) (Caller, bool)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, ok := callerOf(r)
		if !ok {
			refuse(w, "no checked caller")
			return
		}
		var in StartHereRequest
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&in); err != nil || !leaseIDPattern.MatchString(in.LeaseID) {
			http.Error(w, `bad request: send {"lease_id": "..."}`, http.StatusBadRequest)
			return
		}
		l, limit, err := o.Leases.StartOn(r.Context(), c.Customer, o.Machine, in.LeaseID, in.StartToken)
		switch {
		case errors.Is(err, lease.ErrNoLease):
			http.Error(w, "no lease "+in.LeaseID+" on this computer", http.StatusNotFound)
		case errors.Is(err, lease.ErrStartToken):
			http.Error(w, "the step did not show its lease's start token", http.StatusForbidden)
		case errors.Is(err, lease.ErrMove):
			http.Error(w, err.Error(), http.StatusConflict)
		case err != nil:
			log.ErrorContext(r.Context(), "leases: start a step here", "lease_id", in.LeaseID, "err", err)
			http.Error(w, "internal error", http.StatusInternalServerError)
		default:
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Cache-Control", "no-store")
			_ = json.NewEncoder(w).Encode(StartedHere{LeaseID: l.ID, State: string(l.State), MemoryBytes: limit.MemoryBytes})
		}
	})
}
