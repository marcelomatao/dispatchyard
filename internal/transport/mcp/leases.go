package mcptransport

import (
	"context"
	"errors"
	"fmt"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/marcelomatao/dispatchyard/internal/lease"
)

// amountsIn is the estimate or use a lease tool takes, as
// request_lease.input.json and release.input.json describe it.
type amountsIn struct {
	MemoryBytes uint64 `json:"memory_bytes,omitempty"`
	DiskBytes   uint64 `json:"disk_bytes,omitempty"`
	CPUMillis   uint64 `json:"cpu_millis,omitempty"`
	Tokens      uint64 `json:"tokens,omitempty"`
}

func (a amountsIn) amounts() lease.Amounts {
	return lease.Amounts{MemoryBytes: a.MemoryBytes, DiskBytes: a.DiskBytes, CPUMillis: a.CPUMillis, Tokens: a.Tokens}
}

// requestLeaseIn and releaseIn are the lease tools' arguments, and leaseOut
// their result, as their schemas describe them.
type requestLeaseIn struct {
	SessionID string    `json:"session_id"`
	Kind      string    `json:"kind"`
	Repo      string    `json:"repo"`
	Command   string    `json:"command"`
	Estimate  amountsIn `json:"estimate,omitzero"`
}

type releaseIn struct {
	LeaseID string    `json:"lease_id"`
	Used    amountsIn `json:"used,omitzero"`
}

type leaseOut struct {
	LeaseID string `json:"lease_id"`
	State   string `json:"state"`
	Reason  string `json:"reason,omitempty"`
}

func leaseOf(l lease.Lease) leaseOut {
	return leaseOut{LeaseID: l.ID, State: string(l.State), Reason: l.Reason}
}

func leaseHolder(c Caller, session string) lease.Holder {
	return lease.Holder{Customer: c.Customer, SessionID: session, Agent: c.Agent, Owner: c.Owner}
}

// requestLease opens a lease for a step of the calling agent, in one of
// its live sessions.
func (ts *tools) requestLease() mcp.ToolHandlerFor[requestLeaseIn, leaseOut] {
	if ts.leases == nil {
		return refuseAll[requestLeaseIn, leaseOut](noLog("request_lease"))
	}
	return asCaller(func(ctx context.Context, c Caller, in requestLeaseIn) (leaseOut, error) {
		l, err := ts.leases.Request(ctx, leaseHolder(c, in.SessionID),
			lease.Step{Kind: in.Kind, Repo: in.Repo, Command: in.Command}, in.Estimate.amounts())
		switch {
		case errors.Is(err, lease.ErrNoSession):
			// The id matched the schema's pattern, so it is safe to echo.
			return leaseOut{}, fmt.Errorf("no session %s of this agent: call register to start one", in.SessionID)
		case errors.Is(err, lease.ErrStaleSession):
			return leaseOut{}, fmt.Errorf("session %s is stale: call heartbeat to bring it back, "+
				"then ask for the lease again", in.SessionID)
		case errors.Is(err, lease.ErrInvalid):
			// Its message names fields and limits, never the step's text.
			return leaseOut{}, err
		case err != nil:
			return leaseOut{}, ts.failed(ctx, "request_lease", err)
		}
		return leaseOf(l), nil
	})
}

// release hands back the room of one of the calling agent's own leases.
func (ts *tools) release() mcp.ToolHandlerFor[releaseIn, leaseOut] {
	if ts.leases == nil {
		return refuseAll[releaseIn, leaseOut](noLog("release"))
	}
	return asCaller(func(ctx context.Context, c Caller, in releaseIn) (leaseOut, error) {
		l, err := ts.leases.Release(ctx, leaseHolder(c, ""), in.LeaseID, in.Used.amounts())
		switch {
		case errors.Is(err, lease.ErrNoLease):
			return leaseOut{}, fmt.Errorf("no lease %s of this agent", in.LeaseID)
		case errors.Is(err, lease.ErrMove):
			return leaseOut{}, fmt.Errorf("lease %s is already released", in.LeaseID)
		case err != nil:
			return leaseOut{}, ts.failed(ctx, "release", err)
		}
		return leaseOf(l), nil
	})
}
