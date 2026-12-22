package dispatchyard

import (
	"context"
	"fmt"
	"time"
)

// Amounts are how much of each thing a step needs or used. Zero is not
// known.
type Amounts struct {
	MemoryBytes uint64 `json:"memory_bytes,omitempty"`
	DiskBytes   uint64 `json:"disk_bytes,omitempty"`
	CPUMillis   uint64 `json:"cpu_millis,omitempty"`
	Tokens      uint64 `json:"tokens,omitempty"`
}

// RequestLeaseInput asks for room for one step: its kind (build, test,
// render or model_call), its repository and its command, and, if known,
// what it needs.
type RequestLeaseInput struct {
	SessionID string   `json:"session_id"`
	Kind      string   `json:"kind"`
	Repo      string   `json:"repo"`
	Command   string   `json:"command"`
	Estimate  *Amounts `json:"estimate,omitempty"`
}

// Lease is a lease as the broker holds it.
type Lease struct {
	ID string `json:"lease_id"`
	// State is requested, queued, granted, running, released or
	// taken_back.
	State string `json:"state"`
	// Reason is why it waits, was taken back or was released.
	Reason string `json:"reason,omitempty"`
}

// RequestLease asks for a lease. It is not made again after a dropped
// connection, which returns ErrConnectionLost: calling again asks for a
// second lease.
func (c *Client) RequestLease(ctx context.Context, in RequestLeaseInput) (Lease, error) {
	var out Lease
	_, err := c.call(ctx, "request_lease", in, nil, false, &out)
	return out, err
}

// ReleaseInput hands back a lease's room, with what its step used, if
// known.
type ReleaseInput struct {
	LeaseID string   `json:"lease_id"`
	Used    *Amounts `json:"used,omitempty"`
}

// Release hands back a lease's room. It is not made again after a dropped
// connection, which returns ErrConnectionLost.
func (c *Client) Release(ctx context.Context, in ReleaseInput) (Lease, error) {
	var out Lease
	_, err := c.call(ctx, "release", in, nil, false, &out)
	return out, err
}

// QueuedError is WithLease's error when the broker had no room for the
// step: the lease was given up and the step did not run.
type QueuedError struct {
	Lease Lease
}

func (e *QueuedError) Error() string {
	return fmt.Sprintf("dispatchyard: lease %s was queued (%s) and given up; the step did not run",
		e.Lease.ID, e.Lease.Reason)
}

// releaseWait is how long WithLease waits for a release, even when the
// step's context has ended.
const releaseWait = 30 * time.Second

// WithLease holds a lease for the length of step, and always releases it:
// when step returns, fails or panics. It asks for the lease with in; when
// the broker queues it, WithLease gives it up and returns a *QueuedError
// without running step. A failing step's error is returned as it is, even
// if the release fails too; otherwise a failed release is the error. The
// release is sent even after ctx ends.
func (c *Client) WithLease(ctx context.Context, in RequestLeaseInput,
	step func(ctx context.Context, l Lease) error) (err error) {
	l, err := c.RequestLease(ctx, in)
	if err != nil {
		return err
	}
	ran := false
	defer func() {
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), releaseWait)
		defer cancel()
		_, rerr := c.Release(rctx, ReleaseInput{LeaseID: l.ID})
		switch {
		case !ran && err == nil:
			err = &QueuedError{Lease: l}
		case err == nil:
			err = rerr
		}
	}()
	if l.State != "granted" && l.State != "running" {
		return nil
	}
	ran = true
	return step(ctx, l)
}
