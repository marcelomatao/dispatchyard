// Package lease keeps the broker's promises that a step has room to
// finish. A lease moves through six states, each move an event in the
// customer's log: an agent asks for room (requested), waits for it
// (queued) or is given it (granted), starts its step (running), and hands
// the room back (released). A grant that does not start in time lapses
// into released. When a machine gets tight, a lease is taken back: its
// owner is asked to hold or stop, and releases it; the broker never stops
// the step. A lease's session keeps it alive with its heartbeats: when
// they stop, its owner is asked what happened, and the lease is held until
// the owner answers. The package knows no transport.
package lease

import "slices"

// State is where a lease is.
type State string

// The six states.
const (
	Requested State = "requested"
	Queued    State = "queued"
	Granted   State = "granted"
	Running   State = "running"
	Released  State = "released"
	TakenBack State = "taken_back"
)

// moves are the moves a lease may make, from each state.
var moves = map[State][]State{
	Requested: {Queued, Granted, Released},
	Queued:    {Granted, Released},
	Granted:   {Running, Released, TakenBack},
	Running:   {Released, TakenBack},
	TakenBack: {Released},
	Released:  nil,
}

// States returns the six states, in the order a lease meets them.
func States() []State {
	return []State{Requested, Queued, Granted, Running, Released, TakenBack}
}

// Valid reports whether s is one of the six states.
func (s State) Valid() bool {
	_, ok := moves[s]
	return ok
}

// CanMoveTo reports whether a lease in s may move to t.
func (s State) CanMoveTo(t State) bool { return slices.Contains(moves[s], t) }

// Ended reports whether a lease in s can move no more.
func (s State) Ended() bool { return s == Released }

// HoldsRoom reports whether a lease in s holds a machine's or an account's
// room: from its grant until it is released.
func (s State) HoldsRoom() bool { return s == Granted || s == Running || s == TakenBack }
