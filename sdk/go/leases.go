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
	// TaskClass is what kind of task a model_call is for, such as
	// "code-review", by which the broker may choose its model; Level is the
	// highest level of decision the task touches, A to D; and CanWait marks
	// the call as able to wait, for up to a day, for quota that would
	// otherwise go unused. A broker before version 4 of request_lease
	// refuses them.
	TaskClass string `json:"task_class,omitempty"`
	Level     string `json:"level,omitempty"`
	CanWait   bool   `json:"can_wait,omitempty"`
	// Dir, which is not sent, is the working copy of the step's repository.
	// When it is set, WithLease reads from git the size of the change made
	// by the commits under the lease and sends it with the release.
	Dir string `json:"-"`
	// Wait, which is not sent, is how long WithLease waits for a queued
	// lease to be granted, hearing of it through Subscribe. Zero gives a
	// queued lease up at once.
	Wait time.Duration `json:"-"`
}

// Lease is a lease as the broker holds it.
type Lease struct {
	ID string `json:"lease_id"`
	// State is requested, queued, granted, running, released or
	// taken_back.
	State string `json:"state"`
	// Reason is why it waits, was taken back or was released.
	Reason string `json:"reason,omitempty"`
	// StartToken is the lease's start token, which RequestLease gets once
	// from a broker with request_lease version 3. A step on a node agent's
	// machine starts only with it: run it with dispatchyard exec, with the
	// token in DISPATCHYARD_START_TOKEN (StartTokenEnv). Keep it secret.
	StartToken string `json:"start_token,omitempty"`
}

// StartTokenEnv is where dispatchyard exec reads a lease's start token.
const StartTokenEnv = "DISPATCHYARD_START_TOKEN"

// RequestLease asks for a lease, with its start token. It is not made
// again after a dropped connection, which returns ErrConnectionLost:
// calling again asks for a second lease. It needs a broker with
// request_lease version 3.
func (c *Client) RequestLease(ctx context.Context, in RequestLeaseInput) (Lease, error) {
	var out Lease
	args := struct {
		RequestLeaseInput
		OutputVersion string `json:"output_version"`
	}{in, "v3"}
	_, err := c.call(ctx, "request_lease", args, nil, false, &out)
	return out, err
}

// ReleaseInput hands back a lease's room, with what its step used, if
// known.
type ReleaseInput struct {
	LeaseID string   `json:"lease_id"`
	Used    *Amounts `json:"used,omitempty"`
	// Change is the size of the change the step made, as far as the agent
	// knows it; a broker before version 2 of release refuses it.
	Change *Change `json:"change,omitempty"`
	// Outcome is whether the step did what it was for, "succeeded" or
	// "failed": for a model call, whether its result passed the task's tests
	// and review. Release may be called again with it, once, when it is
	// known only later. A broker before version 4 of release refuses it.
	Outcome string `json:"outcome,omitempty"`
}

// Release hands back a lease's room. It is not made again after a dropped
// connection, which returns ErrConnectionLost.
func (c *Client) Release(ctx context.Context, in ReleaseInput) (Lease, error) {
	var out Lease
	_, err := c.call(ctx, "release", in, nil, false, &out)
	return out, err
}

// QueuedError is WithLease's error when the broker had no room for the
// step: the lease was given up, at once or when the wait for its grant
// ended, or the broker released it while it waited. The step did not run.
type QueuedError struct {
	Lease Lease
}

func (e *QueuedError) Error() string {
	if e.Lease.State == "released" {
		return fmt.Sprintf("dispatchyard: lease %s was released while queued (%s); the step did not run",
			e.Lease.ID, e.Lease.Reason)
	}
	return fmt.Sprintf("dispatchyard: lease %s was queued (%s) and given up; the step did not run",
		e.Lease.ID, e.Lease.Reason)
}

// releaseWait is how long WithLease waits for a release, even when the
// step's context has ended.
const releaseWait = 30 * time.Second

// WithLease holds a lease for the length of step, and always releases it:
// when step returns, fails or panics. It asks for the lease with in. When
// the broker queues it, WithLease waits up to in.Wait for the grant; when
// none comes, or the broker releases the lease meanwhile, it gives the
// lease up and returns a *QueuedError without running step. A failing
// step's error is returned as it is, even if the release fails too;
// otherwise a failed release is the error. The release is sent even after
// ctx ends. With in.Dir set, the release carries the change made by the
// commits under the lease, each count git could not give left out.
func (c *Client) WithLease(ctx context.Context, in RequestLeaseInput,
	step func(ctx context.Context, l Lease) error) (err error) {
	var w *grantWatch
	if in.Wait > 0 {
		w = c.watchGrants(ctx, in.SessionID, in.Wait)
		defer w.stop()
	}
	l, err := c.RequestLease(ctx, in)
	if err != nil {
		return err
	}
	if l.State == "queued" && w != nil {
		token := l.StartToken
		l = w.until(l)
		l.StartToken = token
		w.stop()
	}
	ran, base := false, ""
	if in.Dir != "" {
		base = head(ctx, in.Dir)
	}
	defer func() {
		if l.State == "released" { // by the broker, while it waited: nothing to give up
			if err == nil {
				err = &QueuedError{Lease: l}
			}
			return
		}
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), releaseWait)
		defer cancel()
		rel := ReleaseInput{LeaseID: l.ID}
		if ran {
			rel.Change = changeSince(rctx, in.Dir, base)
		}
		_, rerr := c.Release(rctx, rel)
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
