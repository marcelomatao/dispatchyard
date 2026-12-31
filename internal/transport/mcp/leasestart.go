package mcptransport

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/lease"
	"github.com/marcelomatao/dispatchyard/internal/modelkey"
)

// LeaseStartPath is where an agent's own process starts a model call's
// lease, beside the MCP endpoint and behind the same checks: POST with
// {"lease_id"}; the answer is LeaseStarted. It is not an MCP tool, so
// that the model, which reads every tool's result, never sees the wrap.
// Version 1; a change that is not backward compatible gets a new path.
const LeaseStartPath = "/leases/v1/start"

// Starter starts model calls' leases: modelkey.Service.
type Starter interface {
	Start(ctx context.Context, h lease.Holder, id string, own *lease.Key) (modelkey.Started, error)
}

// LeaseStartRequest is what a POST to LeaseStartPath carries.
// A step that got its key from the vault itself gives the vault's id of the
// key, which is not a secret, and when the key ends: the broker then issues
// none, and revokes that one once the lease is released.
type LeaseStartRequest struct {
	LeaseID      string    `json:"lease_id"`
	KeyID        string    `json:"key_id,omitempty"`
	KeyExpiresAt time.Time `json:"key_expires_at,omitzero"`
}

// key returns the key the request names, if any, and whether it is one a
// vault could have issued.
func (r LeaseStartRequest) key() (*lease.Key, bool) {
	switch {
	case r.KeyID == "":
		return nil, r.KeyExpiresAt.IsZero()
	case len(r.KeyID) > 512 || !keyIDPattern.MatchString(r.KeyID) || strings.Contains(r.KeyID, "..") || r.KeyExpiresAt.IsZero():
		return nil, false
	}
	return &lease.Key{ID: r.KeyID, ExpiresAt: r.KeyExpiresAt}, true
}

var keyIDPattern = regexp.MustCompile(`^[A-Za-z0-9_.-]+(/[A-Za-z0-9_.-]+)*$`)

// LeaseStarted is the answer to a POST to LeaseStartPath: the lease, now
// running, the model account it holds, the model the broker chose, empty
// when the agent chooses, and the wrap of the step's key
// with the vault's address to trade it at, both empty with no vault.
type LeaseStarted struct {
	LeaseID      string `json:"lease_id"`
	State        string `json:"state"`
	Account      string `json:"account"`
	Model        string `json:"model,omitempty"`
	Wrapped      string `json:"wrapped,omitempty"`
	VaultAddress string `json:"vault_address,omitempty"`
}

var leaseIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)

// leaseStartHandler starts the lease a request names for the caller
// callerOf finds, which a wrapping handler has checked.
// holds is what a machine lease's start answers in HoldsHeader: "machine"
// where LeaseRunPath is served, HoldsHere where StartHerePath is, or empty.
func leaseStartHandler(s Starter, holds string, log *slog.Logger, callerOf func(*http.Request) (Caller, bool)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, ok := callerOf(r)
		if !ok {
			refuse(w, "no checked caller")
			return
		}
		var in LeaseStartRequest
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&in); err != nil || !leaseIDPattern.MatchString(in.LeaseID) {
			http.Error(w, `bad request: send {"lease_id": "..."}`, http.StatusBadRequest)
			return
		}
		own, ok := in.key()
		if !ok {
			http.Error(w, "bad request: key_id is the vault's id of the step's key, with key_expires_at", http.StatusBadRequest)
			return
		}
		st, err := s.Start(r.Context(), lease.Holder{Customer: c.Customer, Agent: c.Agent, Owner: c.Owner}, in.LeaseID, own)
		if u, ok := errors.AsType[*modelkey.UnrevokedError](err); ok {
			log.ErrorContext(r.Context(), "leases: a key issued for a lease that did not start could not be revoked; it lives until it expires",
				"lease_id", in.LeaseID, "key_id", u.KeyID, "err", u.Revoke)
		}
		switch {
		case errors.Is(err, lease.ErrNoLease):
			// The id matched the pattern, so it is safe to echo.
			http.Error(w, "no lease "+in.LeaseID+" of this agent", http.StatusNotFound)
			return
		case errors.Is(err, lease.ErrHoldsMachine) && holds != "":
			// Its step runs on its machine, or goes to LeaseRunPath.
			w.Header().Set(HoldsHeader, holds)
			http.Error(w, err.Error(), http.StatusConflict)
			return
		case errors.Is(err, lease.ErrMove):
			// Its message names the lease, its state and machine only.
			http.Error(w, err.Error(), http.StatusConflict)
			return
		case errors.Is(err, modelkey.ErrVault):
			log.WarnContext(r.Context(), "leases: the vault issued no key", "lease_id", in.LeaseID, "err", err)
			http.Error(w, "the vault issued no key; the lease is still granted: try again, or, where steps get their own keys, run exec with --vault", http.StatusServiceUnavailable)
			return
		case err != nil:
			log.ErrorContext(r.Context(), "leases: start a model call", "lease_id", in.LeaseID, "err", err)
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		_ = json.NewEncoder(w).Encode(LeaseStarted{
			LeaseID: st.Lease.ID, State: string(st.Lease.State), Account: st.Lease.Account, Model: st.Lease.Model,
			Wrapped: st.Wrapped, VaultAddress: st.VaultAddress,
		})
	})
}
