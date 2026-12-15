package checkpoint

import (
	"context"
	"errors"
	"fmt"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
)

// Errors Verify returns, each wrapped in an *Error that names the seq.
var (
	// ErrMismatch is returned for a checkpoint that does not match the log:
	// the log's event at its seq has another hash, or it is filed out of
	// order or under another customer.
	ErrMismatch = errors.New("checkpoint: does not match the log")
	// ErrMissing is returned for a log that has events and no checkpoint.
	ErrMissing = errors.New("checkpoint: missing")
	// ErrTruncated is returned for a log that ends before its latest
	// checkpoint: events were dropped from the end.
	ErrTruncated = errors.New("checkpoint: log ends before a checkpoint")
)

// Verify checks customer's log against its signed checkpoints. It reads the
// whole log from seq 1 in pages and checks:
//
//   - the hash chain (eventlog.VerifyChain; its error wraps eventlog.ErrBrokenChain);
//   - every checkpoint's signature, by a key v trusts (ErrBadSignature, ErrUnknownKey);
//   - that checkpoints are the customer's and in increasing seq order (ErrMismatch);
//   - that the log's event at each checkpoint's seq has the checkpoint's hash
//     (ErrMismatch), which catches a changed and resealed last event;
//   - that the log reaches the latest checkpoint (ErrTruncated), which catches
//     events dropped from the end;
//   - that a log with events has at least one checkpoint (ErrMissing).
//
// Events after the latest checkpoint are checked only by the chain. A deleted
// checkpoint is caught only when it was the customer's last one; keeping
// checkpoints out of reach of whoever can write the log is what makes the
// rest count.
func Verify(ctx context.Context, log eventlog.Store, checkpoints Store, v *Verifier, customer eventlog.CustomerID) error {
	list, err := checkpoints.List(ctx, customer)
	if err != nil {
		return fmt.Errorf("checkpoint: list checkpoints of %s: %w", customer, err)
	}
	for i, cp := range list {
		if cp.Customer != customer {
			return newError(ErrMismatch, cp, "filed under customer %q", customer)
		}
		if err := v.Verify(cp); err != nil {
			return err
		}
		if i > 0 && cp.Anchor.Seq <= list[i-1].Anchor.Seq {
			return newError(ErrMismatch, cp, "listed after the checkpoint at seq %d", list[i-1].Anchor.Seq)
		}
	}

	var head eventlog.Anchor
	next := 0 // the first checkpoint not yet matched against the log
	err = readEvents(ctx, log, customer, 0, 0, func(events []eventlog.Event) error {
		if err := eventlog.VerifyChain(head, events); err != nil {
			return err
		}
		for _, e := range events {
			if next < len(list) && list[next].Anchor.Seq == e.Seq {
				if cp := list[next]; cp.Anchor.Hash != e.Hash {
					return newError(ErrMismatch, cp, "the log's event has hash %x, the checkpoint %x", e.Hash[:8], cp.Anchor.Hash[:8])
				}
				next++
			}
		}
		head = events[len(events)-1].Anchor()
		return nil
	})
	var cerr *Error
	if errors.As(err, &cerr) {
		return cerr
	}
	if err != nil {
		return fmt.Errorf("checkpoint: verify %s: %w", customer, err)
	}

	switch {
	case next < len(list):
		latest := list[len(list)-1]
		return newError(ErrTruncated, latest, "the log ends at seq %d", head.Seq)
	case head.Seq > 0 && len(list) == 0:
		return &Error{Kind: ErrMissing, Customer: customer, Seq: head.Seq,
			Reason: fmt.Sprintf("the log has %d events and no checkpoint", head.Seq)}
	}
	return nil
}
