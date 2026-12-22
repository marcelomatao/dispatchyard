package lease

import (
	"fmt"
	"testing"
)

// Every move a lease may make, and only those. A lease asks for room,
// waits in the queue or is granted at once, starts running, and hands the
// room back; a grant that does not start in time lapses into released; a
// running lease, or a granted one, may be taken back, and its owner then
// releases it. Released is the end.
func TestMoves(t *testing.T) {
	allowed := map[[2]State]bool{
		{Requested, Queued}:   true,
		{Requested, Granted}:  true,
		{Requested, Released}: true,
		{Queued, Granted}:     true,
		{Queued, Released}:    true,
		{Granted, Running}:    true,
		{Granted, Released}:   true,
		{Granted, TakenBack}:  true,
		{Running, Released}:   true,
		{Running, TakenBack}:  true,
		{TakenBack, Released}: true,
		{TakenBack, Running}:  false, // the broker never gives back what it took back
		{Released, Requested}: false,
	}
	for _, from := range States() {
		for _, to := range States() {
			want := allowed[[2]State{from, to}]
			if got := from.CanMoveTo(to); got != want {
				t.Errorf("%s -> %s: CanMoveTo = %v, want %v", from, to, got, want)
			}
		}
	}
	if Requested.CanMoveTo("nowhere") || State("nowhere").CanMoveTo(Released) {
		t.Error("a state that does not exist took part in a move")
	}
}

func TestStates(t *testing.T) {
	want := "[requested queued granted running released taken_back]"
	if got := fmt.Sprint(States()); got != want {
		t.Errorf("States() = %s, want %s", got, want)
	}
	for _, s := range States() {
		if s.Ended() != (s == Released) {
			t.Errorf("%s.Ended() = %v", s, s.Ended())
		}
		if !s.Valid() {
			t.Errorf("%s is not valid", s)
		}
	}
	if State("").Valid() || State("lapsed").Valid() {
		t.Error("a state that does not exist is valid")
	}
	// Room is held from the grant until the lease is released.
	for s, holds := range map[State]bool{Requested: false, Queued: false, Granted: true, Running: true, TakenBack: true, Released: false} {
		if s.HoldsRoom() != holds {
			t.Errorf("%s.HoldsRoom() = %v, want %v", s, s.HoldsRoom(), holds)
		}
	}
}
