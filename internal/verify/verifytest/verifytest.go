// Package verifytest is the tamper suite every eventlog.Store runs against
// verify.Log: it writes a sound log through the store, changes the stored rows
// directly in the database, as someone with access to the database could, and
// checks that verify names the first damaged event.
package verifytest

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/eventlog/storetest"
	"github.com/marcelomatao/dispatchyard/internal/verify"
)

// Tamperer changes one customer's stored rows behind the store's back. Each
// store's tests implement it with a connection the store's own role could not
// use for this.
type Tamperer interface {
	// FlipBodyByte XORs the byte at offset of the stored canonical body of
	// the row at seq with mask.
	FlipBodyByte(ctx context.Context, c eventlog.CustomerID, seq uint64, offset int, mask byte) error
	// Delete removes the row at seq.
	Delete(ctx context.Context, c eventlog.CustomerID, seq uint64) error
	// SwapSeqs swaps the sequence numbers the rows at a and b are stored under.
	SwapSeqs(ctx context.Context, c eventlog.CustomerID, a, b uint64) error
	// Insert stores e under e.Seq, after moving the rows at and after e.Seq
	// up by one seq each.
	Insert(ctx context.Context, c eventlog.CustomerID, e eventlog.Event) error
}

// The kinds of damage, picked by the fuzz input's op modulo their count.
const (
	opFlip = iota
	opDelete
	opSwap
	opInsert
	opCount
)

// customers numbers each input's customer, so inputs share a store and never
// each other's rows.
var customers atomic.Uint64

// Fuzz runs the tamper suite as a fuzz target on log, damaging rows with
// tamper. Its seed corpus covers every kind of damage, so a plain go test run
// checks each against the store. Each input writes its own customer's log.
func Fuzz(f *testing.F, log eventlog.Store, tamper Tamperer) {
	for _, seed := range []struct {
		n, op, at uint8 // n+2 events, at modulo their count
		arg       uint16
		mask, pg  uint8
	}{
		{6, opFlip, 0, 0, 0x01, 0},    // the magic of the first event
		{6, opFlip, 3, 150, 0x80, 2},  // somewhere in the middle
		{6, opFlip, 7, 9999, 0x00, 1}, // the last event; a zero mask flips bit 0
		{6, opDelete, 0, 0, 0, 2},
		{6, opDelete, 4, 0, 0, 3},
		{6, opDelete, 7, 0, 0, 0}, // the last event: a shorter sound log
		{6, opSwap, 0, 0, 0, 1},
		{6, opSwap, 2, 3, 0, 4},
		{6, opSwap, 7, 0, 0, 2}, // the last event, swapped with the one before
		{6, opInsert, 0, 0, 0, 1},
		{6, opInsert, 4, 0, 0, 3},
		{6, opInsert, 7, 0, 0, 7},
		{0, opSwap, 0, 0, 0, 0}, // the smallest log
	} {
		f.Add(seed.n, seed.op, seed.at, seed.arg, seed.mask, seed.pg)
	}
	f.Fuzz(func(t *testing.T, n, op, at uint8, arg uint16, mask, pg uint8) {
		run(t, log, tamper, input{
			n: 2 + int(n)%15, op: int(op) % opCount, at: int(at),
			arg: int(arg), mask: mask | 1, page: 1 + int(pg)%8,
		})
	})
}

type input struct {
	n, op, at, arg int
	mask           byte
	page           int
}

func run(t *testing.T, log eventlog.Store, tamper Tamperer, in input) {
	ctx := t.Context()
	c := eventlog.CustomerID(fmt.Sprintf("tamper-%d", customers.Add(1)))
	events := storetest.Events(c, eventlog.Anchor{}, in.n)
	if err := log.Append(ctx, eventlog.Anchor{}, events); err != nil {
		t.Fatalf("append %d events: %v", in.n, err)
	}
	opts := verify.Options{PageSize: in.page}
	if _, err := verify.Log(ctx, log, c, opts); err != nil {
		t.Fatalf("verify the log before any damage: %v", err)
	}

	k := 1 + in.at%in.n // the place of the event damaged, from 1
	var want uint64     // the seq verify must name; 0 for a log still sound
	var err error
	switch in.op {
	case opFlip:
		body := events[k-1].MarshalCanonical()
		err = tamper.FlipBodyByte(ctx, c, seq(k), in.arg%len(body), in.mask)
		want = seq(k)
	case opDelete:
		err = tamper.Delete(ctx, c, seq(k))
		if k < in.n {
			want = seq(k)
		}
	case opSwap:
		a, b := k, k-1
		if k < in.n {
			b = k + 1 + in.arg%(in.n-k)
		}
		a, b = min(a, b), max(a, b)
		err = tamper.SwapSeqs(ctx, c, seq(a), seq(b))
		want = seq(a)
	case opInsert:
		// A forged event that continues the chain from the one before it:
		// the event it pushes up no longer sits at its own seq.
		var prev eventlog.Anchor
		if k > 1 {
			prev = events[k-2].Anchor()
		}
		forged := events[k-1]
		forged.Actor = "forger"
		err = tamper.Insert(ctx, c, forged.Seal(prev))
		want = seq(k + 1)
	}
	if err != nil {
		t.Fatalf("tamper (op %d at seq %d): %v", in.op, k, err)
	}

	_, err = verify.Log(ctx, log, c, opts)
	var b *verify.Break
	switch {
	case want == 0 && err != nil:
		t.Fatalf("op %d at seq %d of %d: got %v, want a sound log", in.op, k, in.n, err)
	case want == 0:
	case !errors.As(err, &b):
		t.Fatalf("op %d at seq %d of %d: got %v, want a break at seq %d", in.op, k, in.n, err, want)
	case b.Customer != c || b.Seq != want:
		t.Fatalf("op %d at seq %d of %d: break for %q at seq %d (%s), want %q at seq %d",
			in.op, k, in.n, b.Customer, b.Seq, b.Reason, c, want)
	}
}

// seq is the sequence number of the event at place i, from 1.
func seq(i int) uint64 {
	return uint64(i) //nolint:gosec // i is at most a few dozen, never negative
}
