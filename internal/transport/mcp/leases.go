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
	// Urgency and OutputVersion are version 2's: how soon the step needs
	// room, and whether to answer with its place in the queue.
	Urgency       string `json:"urgency,omitempty"`
	OutputVersion string `json:"output_version,omitempty"`
	// TaskClass, Level and CanWait are version 4's, for model calls.
	TaskClass string `json:"task_class,omitempty"`
	Level     string `json:"level,omitempty"`
	CanWait   bool   `json:"can_wait,omitempty"`
}

type releaseIn struct {
	LeaseID string    `json:"lease_id"`
	Used    amountsIn `json:"used,omitzero"`
	// Change is version 2's: the size of the change the step made.
	Change *lease.Change `json:"change,omitempty"`
	// Outcome is version 4's: whether the step did what it was for.
	Outcome string `json:"outcome,omitempty"`
}

type leaseOut struct {
	LeaseID string `json:"lease_id"`
	State   string `json:"state"`
	Reason  string `json:"reason,omitempty"`
	// Change is the change recorded with a release, given back only to a
	// caller that sent one, since version 1's output has no such field.
	Change *lease.Change `json:"change,omitempty"`
	// Place is a queued step's place in the queue, given back only to a
	// caller of request_lease that asks for output version 2 or 3.
	Place int `json:"place,omitempty"`
	// StartToken is the lease's start token, given back only to a caller
	// of request_lease that asks for output version 3.
	StartToken string `json:"start_token,omitempty"`
	// Outcome is the outcome recorded with a release, given back only to a
	// caller that sent one.
	Outcome string `json:"outcome,omitempty"`
	// Review is "person" for a change far above what is usual, given back
	// only to a caller that sent an outcome with it.
	Review string `json:"review,omitempty"`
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
		h := leaseHolder(c, in.SessionID)
		step := lease.Step{Kind: in.Kind, Repo: in.Repo, Command: in.Command, Urgency: in.Urgency,
			TaskClass: in.TaskClass, Level: in.Level, CanWait: in.CanWait}
		var l lease.Lease
		var token string
		var err error
		if in.OutputVersion == "v3" {
			l, token, err = ts.leases.RequestStartable(ctx, h, step, in.Estimate.amounts())
		} else {
			l, err = ts.leases.Request(ctx, h, step, in.Estimate.amounts())
		}
		switch {
		case errors.Is(err, lease.ErrNoSession):
			// The id matched the schema's pattern, so it is safe to echo.
			return leaseOut{}, fmt.Errorf("no session %s of this agent: call register to start one", in.SessionID)
		case errors.Is(err, lease.ErrStaleSession):
			return leaseOut{}, fmt.Errorf("session %s is stale: call heartbeat to bring it back, "+
				"then ask for the lease again", in.SessionID)
		case errors.Is(err, lease.ErrInvalid), errors.Is(err, lease.ErrQueueFull):
			// Its message names fields, counts and limits, never the
			// step's text.
			return leaseOut{}, err
		case err != nil:
			return leaseOut{}, ts.failed(ctx, "request_lease", err)
		}
		out := leaseOf(l)
		out.StartToken = token
		if in.OutputVersion != "" && in.OutputVersion != "v1" && l.State == lease.Queued {
			if err := ts.leases.Read(ctx, c.Customer, func(v *lease.View) { out.Place = v.Place(l.ID) }); err != nil {
				return leaseOut{}, ts.failed(ctx, "request_lease", err)
			}
		}
		return out, nil
	})
}

// release hands back the room of one of the calling agent's own leases.
func (ts *tools) release() mcp.ToolHandlerFor[releaseIn, leaseOut] {
	if ts.leases == nil {
		return refuseAll[releaseIn, leaseOut](noLog("release"))
	}
	return asCaller(func(ctx context.Context, c Caller, in releaseIn) (leaseOut, error) {
		var change lease.Change
		if in.Change != nil {
			change = *in.Change
		}
		h := leaseHolder(c, "")
		l, err := ts.leases.Release(ctx, h, in.LeaseID, in.Used.amounts(), change)
		if in.Outcome != "" && (err == nil || errors.Is(err, lease.ErrMove)) {
			// With the release, or for a lease released before. An outcome its
			// runner gave stands: then the release alone counts.
			told, notTold := ts.leases.Outcome(ctx, h, in.LeaseID, in.Outcome)
			if notTold == nil {
				l, err = told, nil
			} else if !errors.Is(notTold, lease.ErrMove) {
				err = notTold
			}
		}
		switch {
		case errors.Is(err, lease.ErrNoLease):
			return leaseOut{}, fmt.Errorf("no lease %s of this agent", in.LeaseID)
		case errors.Is(err, lease.ErrMove):
			if in.Outcome != "" {
				return leaseOut{}, fmt.Errorf("lease %s is already released, and has its outcome or never started", in.LeaseID)
			}
			return leaseOut{}, fmt.Errorf("lease %s is already released", in.LeaseID)
		case err != nil:
			return leaseOut{}, ts.failed(ctx, "release", err)
		}
		out := leaseOf(l)
		if in.Change != nil {
			out.Change = l.Change
		}
		if in.Outcome != "" {
			out.Outcome = l.Outcome
			if l.OverUsual > 0 {
				out.Review = "person"
			}
		}
		return out, nil
	})
}
