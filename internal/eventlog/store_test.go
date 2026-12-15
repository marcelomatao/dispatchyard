package eventlog

import (
	"errors"
	"math/rand/v2"
	"testing"
)

func TestCheckBatch(t *testing.T) {
	r := rand.New(rand.NewPCG(23, 24))
	events := chain(r, Anchor{}, 3)
	if err := CheckBatch(Anchor{}, events); err != nil {
		t.Fatalf("a sealed chain from the start: %v", err)
	}
	if err := CheckBatch(events[0].Anchor(), events[1:]); err != nil {
		t.Fatalf("a sealed chain from event 1: %v", err)
	}
	other := events[2]
	other.Customer = "globex"
	tests := map[string]struct {
		after Anchor
		batch []Event
	}{
		"empty":              {Anchor{}, nil},
		"gap":                {Anchor{}, []Event{events[0], events[2]}},
		"wrong start":        {Anchor{}, events[1:]},
		"wrong previous":     {Anchor{Seq: 1, Hash: Hash{1}}, events[1:]},
		"two customers":      {Anchor{}, []Event{events[0], events[1], other}},
		"no customer at all": {Anchor{}, []Event{func() Event { e := events[0]; e.Customer = ""; return e }()}},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			if err := CheckBatch(tt.after, tt.batch); !errors.Is(err, ErrInvalid) {
				t.Errorf("got %v, want ErrInvalid", err)
			}
		})
	}
}
