package eventlog

import (
	"context"
	"errors"
	"fmt"
)

// ErrConflict is returned by Store.Append when the anchor given is no longer
// the customer's last event: another writer appended first.
var ErrConflict = errors.New("eventlog: the log moved on; read the head and retry")

// Store keeps each customer's events, in order, append-only. The SQLite,
// Postgres and in-memory stores implement it, and all pass the same suite in
// package storetest.
type Store interface {
	// Append adds a batch of sealed events for one customer, all or nothing.
	// after must be the customer's current head, or Append returns ErrConflict;
	// the batch must continue the chain from it (see CheckBatch).
	Append(ctx context.Context, after Anchor, events []Event) error
	// Read returns up to limit events of the customer with Seq >= from, in order.
	Read(ctx context.Context, customer CustomerID, from uint64, limit int) ([]Event, error)
	// Head returns the customer's last event as an anchor, or the zero Anchor.
	Head(ctx context.Context, customer CustomerID) (Anchor, error)
	// Wait returns once the customer has an event with Seq > after, or with the
	// context's error when ctx ends first.
	Wait(ctx context.Context, customer CustomerID, after uint64) error
}

// Importer is a Store that takes in a customer's log of any length as one
// append. The SQLite, Postgres and in-memory stores are.
type Importer interface {
	Store
	// Import calls fill once, with a function that adds the next batch of
	// customer's sealed events, and keeps every batch or none: when fill, or
	// add, returns an error, nothing was appended. The first batch starts the
	// customer's log and each other one continues the chain from the batch
	// before it. The customer must have no event yet, or Import returns
	// ErrConflict without calling fill, and nobody else appends to their log
	// until it returns. fill must not call the store, and may use a batch's
	// slice again after add returns.
	Import(ctx context.Context, customer CustomerID, fill func(add func([]Event) error) error) error
}

// CheckImport is what an Importer checks of a batch it is to add after the
// batches up to after: CheckBatch, for customer's events only.
func CheckImport(customer CustomerID, after Anchor, events []Event) error {
	if err := CheckBatch(after, events); err != nil {
		return err
	}
	if events[0].Customer != customer {
		return fmt.Errorf("%w: a batch of %q in the log of %q", ErrInvalid, events[0].Customer, customer)
	}
	return nil
}

// CheckBatch checks that a batch is non-empty, belongs to one customer and
// continues the chain from after: sequence numbers in order with no gap, and
// each previous hash pointing at the event before it. Stores call it before
// writing. It does not recompute hashes; VerifyChain does that.
func CheckBatch(after Anchor, events []Event) error {
	if len(events) == 0 {
		return fmt.Errorf("%w: empty batch", ErrInvalid)
	}
	if events[0].Customer == "" {
		return fmt.Errorf("%w: event has no customer", ErrInvalid)
	}
	prev := after
	for i, e := range events {
		switch {
		case e.Customer != events[0].Customer:
			return fmt.Errorf("%w: batch mixes customers %q and %q", ErrInvalid, events[0].Customer, e.Customer)
		case e.Seq != prev.Seq+1:
			return fmt.Errorf("%w: event %d has seq %d, want %d", ErrInvalid, i, e.Seq, prev.Seq+1)
		case e.PrevHash != prev.Hash:
			return fmt.Errorf("%w: event %d (seq %d) does not point at the event before it", ErrInvalid, i, e.Seq)
		}
		prev = e.Anchor()
	}
	return nil
}
