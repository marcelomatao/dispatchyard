package eventlog

import (
	"crypto/sha256"
	"errors"
	"fmt"
)

// Anchor is the point a chain continues from: the sequence number and hash of
// the last event before it. The zero Anchor is the start of a customer's log.
type Anchor struct {
	Seq  uint64
	Hash Hash
}

// Anchor returns the point the next event continues from.
func (e Event) Anchor() Anchor { return Anchor{Seq: e.Seq, Hash: e.Hash} }

// ComputeHash returns the SHA-256 of the event's canonical bytes with the Hash
// field zeroed, so it covers every other field, the previous hash included.
func (e Event) ComputeHash() Hash {
	e.Hash = Hash{}
	return sha256.Sum256(e.MarshalCanonical())
}

// Seal returns the event placed right after prev: its Seq, PrevHash and Hash set.
func (e Event) Seal(prev Anchor) Event {
	e.Seq = prev.Seq + 1
	e.PrevHash = prev.Hash
	e.Hash = e.ComputeHash()
	return e
}

// ErrBrokenChain is wrapped by every *ChainError.
var ErrBrokenChain = errors.New("eventlog: broken hash chain")

// ChainError names the first event where a chain breaks.
type ChainError struct {
	Index  int    // position in the events given to VerifyChain
	Seq    uint64 // the sequence number that event should have
	Reason string
}

func (e *ChainError) Error() string {
	return fmt.Sprintf("eventlog: hash chain broken at seq %d (event %d): %s", e.Seq, e.Index, e.Reason)
}

func (e *ChainError) Unwrap() error { return ErrBrokenChain }

// VerifyChain checks that events form one unbroken chain for one customer,
// continuing from anchor, and returns a *ChainError for the first event that
// does not. It catches any changed, dropped, reordered or inserted event before
// the last one. A changed last event that was resealed is caught only against a
// signed checkpoint.
func VerifyChain(anchor Anchor, events []Event) error {
	prev := anchor
	for i, e := range events {
		broken := func(reason string, args ...any) error {
			return &ChainError{Index: i, Seq: prev.Seq + 1, Reason: fmt.Sprintf(reason, args...)}
		}
		switch {
		case e.Seq != prev.Seq+1:
			return broken("sequence number is %d", e.Seq)
		case e.PrevHash != prev.Hash:
			return broken("previous hash does not match the event before it")
		case e.Customer != events[0].Customer:
			return broken("customer %q in a chain for %q", e.Customer, events[0].Customer)
		case e.Hash != e.ComputeHash():
			return broken("hash does not match the event's contents")
		}
		prev = e.Anchor()
	}
	return nil
}
