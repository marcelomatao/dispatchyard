package eventlog

import (
	"errors"
	"math/rand/v2"
	"testing"
)

// chain builds n sealed events for one customer, starting after anchor.
func chain(r *rand.Rand, anchor Anchor, n int) []Event {
	events := make([]Event, n)
	prev := anchor
	for i := range events {
		e := randomEvent(r)
		e.Customer = "acme"
		events[i] = e.Seal(prev)
		prev = events[i].Anchor()
	}
	return events
}

func TestSealSetsTheChainFields(t *testing.T) {
	r := rand.New(rand.NewPCG(11, 12))
	events := chain(r, Anchor{}, 3)
	for i, e := range events {
		if e.Seq != uint64(i+1) {
			t.Errorf("event %d has seq %d, want %d", i, e.Seq, i+1)
		}
		if e.Hash != e.ComputeHash() {
			t.Errorf("event %d: stored hash is not the computed hash", i)
		}
	}
	if events[0].PrevHash != (Hash{}) {
		t.Errorf("the first event's previous hash is %x, want zero", events[0].PrevHash)
	}
	if events[2].PrevHash != events[1].Hash {
		t.Errorf("event 2 does not point at event 1")
	}
}

func TestComputeHashIgnoresTheStoredHash(t *testing.T) {
	e := chain(rand.New(rand.NewPCG(13, 14)), Anchor{}, 1)[0]
	want := e.ComputeHash()
	e.Hash = Hash{1, 2, 3}
	if e.ComputeHash() != want {
		t.Error("the hash depends on the stored hash field")
	}
}

func TestVerifyChainAcceptsAnIntactChain(t *testing.T) {
	r := rand.New(rand.NewPCG(15, 16))
	events := chain(r, Anchor{}, 50)
	if err := VerifyChain(Anchor{}, events); err != nil {
		t.Fatalf("intact chain: %v", err)
	}
	// A range from the middle verifies against the event before it.
	if err := VerifyChain(events[19].Anchor(), events[20:]); err != nil {
		t.Fatalf("range from event 21: %v", err)
	}
	if err := VerifyChain(Anchor{}, nil); err != nil {
		t.Fatalf("empty chain: %v", err)
	}
}

// brokenAt asserts that err is a *ChainError naming the event at index.
func brokenAt(t *testing.T, err error, index int) {
	t.Helper()
	var ce *ChainError
	if !errors.As(err, &ce) || !errors.Is(err, ErrBrokenChain) {
		t.Fatalf("got %v, want a ChainError", err)
	}
	if ce.Index != index {
		t.Fatalf("chain broken at index %d (%s), want %d", ce.Index, ce.Reason, index)
	}
}

func TestVerifyChainNamesTheFirstBrokenEvent(t *testing.T) {
	r := rand.New(rand.NewPCG(17, 18))
	for trial := range 300 {
		events := chain(r, Anchor{}, 2+r.IntN(30))
		k := r.IntN(len(events))
		bad := append([]Event(nil), events...)
		want := k
		switch op := trial % 6; op {
		case 0: // change a field
			bad[k].Actor += "!"
		case 1: // change the stored hash
			bad[k].Hash[0]++
		case 2: // drop an event
			bad = append(bad[:k], bad[k+1:]...)
			if k == len(bad) {
				continue // dropping the last event leaves a valid shorter chain
			}
		case 3: // swap two events
			if k == len(bad)-1 {
				k--
				want = k
			}
			bad[k], bad[k+1] = bad[k+1], bad[k]
		case 4: // insert an event sealed after the one before it
			extra := randomEvent(r)
			extra.Customer = "acme"
			anchor := Anchor{}
			if k > 0 {
				anchor = bad[k-1].Anchor()
			}
			bad = append(bad[:k], append([]Event{extra.Seal(anchor)}, bad[k:]...)...)
			want = k + 1
			if want == len(bad) {
				continue // appending at the end is a valid longer chain
			}
		case 5: // change an event and reseal it: the next one no longer points at it
			if k == len(bad)-1 {
				continue // the tip can be resealed; checkpoints catch that
			}
			bad[k].Subject += "!"
			anchor := Anchor{}
			if k > 0 {
				anchor = bad[k-1].Anchor()
			}
			bad[k] = bad[k].Seal(anchor)
			want = k + 1
		}
		brokenAt(t, VerifyChain(Anchor{}, bad), want)
	}
}

func TestVerifyChainRefusesAnotherCustomersEvent(t *testing.T) {
	r := rand.New(rand.NewPCG(19, 20))
	events := chain(r, Anchor{}, 5)
	events[3].Customer = "globex"
	events[3] = events[3].Seal(events[2].Anchor())
	events[4] = events[4].Seal(events[3].Anchor())
	brokenAt(t, VerifyChain(Anchor{}, events), 3)
}

func TestVerifyChainChecksTheAnchor(t *testing.T) {
	r := rand.New(rand.NewPCG(21, 22))
	events := chain(r, Anchor{}, 5)
	brokenAt(t, VerifyChain(Anchor{Seq: 1, Hash: events[0].Hash}, events[2:]), 0)
	brokenAt(t, VerifyChain(Anchor{Seq: 2, Hash: Hash{9}}, events[2:]), 0)
}
