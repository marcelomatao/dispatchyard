// Package verify checks a customer's whole event log as it is stored: the hash
// chain from the first event to the last, read in pages from any
// eventlog.Store, and, when given, the customer's signed checkpoints. It names
// the first event where the log stops being sound.
package verify

import (
	"context"
	"errors"
	"fmt"

	"github.com/marcelomatao/dispatchyard/internal/checkpoint"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
)

// DefaultPageSize is how many events Log reads at a time when Options sets none.
const DefaultPageSize = 1000

// Options tunes Log. The zero value checks the chain only.
type Options struct {
	// PageSize is how many events to read at a time; 0 means DefaultPageSize.
	PageSize int
	// Checkpoints, when set, are checked against the log after the chain,
	// with signatures checked by Verifier, which must then be set too.
	Checkpoints checkpoint.Store
	Verifier    *checkpoint.Verifier
}

// Break names the first event where a customer's log stops being sound.
type Break struct {
	Customer eventlog.CustomerID
	// Seq is the sequence number the broken event should have: the first
	// event that is changed, missing, out of place, or that does not decode.
	Seq    uint64
	Reason string
	// Err is what found it: an *eventlog.ChainError, a store's error wrapping
	// eventlog.ErrMalformed, or a *checkpoint.Error.
	Err error
}

func (b *Break) Error() string {
	return fmt.Sprintf("verify: log of customer %q breaks at seq %d: %s", b.Customer, b.Seq, b.Reason)
}

func (b *Break) Unwrap() error { return b.Err }

// Log reads customer's log from seq 1 to its end and checks that it forms one
// unbroken hash chain, carried across page boundaries, and then that it
// matches its checkpoints when opts gives them. It returns the anchor of the
// last event checked when the log is sound, a *Break for the first event
// where it is not, and any other error when the log could not be read.
//
// A row the store cannot decode is located by reading again one event at a
// time, so the Break names its seq. A changed and resealed last event, and
// events dropped from the end, are found only with checkpoints.
func Log(ctx context.Context, log eventlog.Store, customer eventlog.CustomerID, opts Options) (eventlog.Anchor, error) {
	size := opts.PageSize
	switch {
	case size == 0:
		size = DefaultPageSize
	case size < 0:
		return eventlog.Anchor{}, fmt.Errorf("verify: page size %d", size)
	}
	if opts.Checkpoints != nil && opts.Verifier == nil {
		return eventlog.Anchor{}, errors.New("verify: checkpoints given with no verifier")
	}
	var head eventlog.Anchor
	for {
		page, bad, err := readPage(ctx, log, customer, head.Seq+1, size)
		if err != nil {
			return head, err
		}
		if err := eventlog.VerifyChain(head, page); err != nil {
			var ce *eventlog.ChainError
			if errors.As(err, &ce) {
				return head, &Break{Customer: customer, Seq: ce.Seq, Reason: ce.Reason, Err: err}
			}
			return head, fmt.Errorf("verify: %w", err)
		}
		if len(page) > 0 {
			head = page[len(page)-1].Anchor()
		}
		if bad != nil {
			// The events before it are sound, so the break is right after them.
			return head, &Break{Customer: customer, Seq: head.Seq + 1,
				Reason: fmt.Sprintf("the stored event does not decode: %v", bad), Err: bad}
		}
		if len(page) == 0 {
			break
		}
	}
	if opts.Checkpoints == nil {
		return head, nil
	}
	return head, checkCheckpoints(ctx, log, customer, opts)
}

// readPage reads up to size events from seq from. When the store reports a
// row it cannot decode, it reads again one event at a time and returns the
// events before that row, and the store's error as bad.
func readPage(ctx context.Context, log eventlog.Store, customer eventlog.CustomerID, from uint64, size int) (page []eventlog.Event, bad, err error) {
	page, err = log.Read(ctx, customer, from, size)
	switch {
	case err == nil:
		return page, nil, nil
	case !errors.Is(err, eventlog.ErrMalformed):
		return nil, nil, fmt.Errorf("verify: read %s from seq %d: %w", customer, from, err)
	}
	page = nil
	for len(page) < size {
		one, err := log.Read(ctx, customer, from, 1)
		switch {
		case errors.Is(err, eventlog.ErrMalformed):
			return page, err, nil
		case err != nil:
			return nil, nil, fmt.Errorf("verify: read %s seq %d: %w", customer, from, err)
		case len(one) == 0:
			return page, nil, nil // the bad row is gone: read again from here
		}
		page = append(page, one[0])
		from = one[0].Seq + 1
	}
	return page, nil, nil
}

// checkCheckpoints runs checkpoint.Verify, which reads the log a second time,
// and turns the first mismatch it finds into a *Break.
func checkCheckpoints(ctx context.Context, log eventlog.Store, customer eventlog.CustomerID, opts Options) error {
	err := checkpoint.Verify(ctx, log, opts.Checkpoints, opts.Verifier, customer)
	var cerr *checkpoint.Error
	var ce *eventlog.ChainError
	switch {
	case err == nil:
		return nil
	case errors.As(err, &cerr):
		return &Break{Customer: customer, Seq: cerr.Seq, Reason: fmt.Sprintf("%v: %s", cerr.Kind, cerr.Reason), Err: err}
	case errors.As(err, &ce):
		// The log changed between the two reads.
		return &Break{Customer: customer, Seq: ce.Seq, Reason: ce.Reason, Err: err}
	}
	return fmt.Errorf("verify: checkpoints of %s: %w", customer, err)
}
