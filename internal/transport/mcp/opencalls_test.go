package mcptransport

import "testing"

// An agent may hold only so many waits open; another agent is counted
// apart, and a wait that ends makes room.
func TestOpenCallsBoundEachAgent(t *testing.T) {
	o := newOpenCalls(2)
	other := Caller{Customer: "acme", Agent: "test-bot"}
	first, ok1 := o.enter(buildBot)
	_, ok2 := o.enter(buildBot)
	_, ok3 := o.enter(buildBot)
	if !ok1 || !ok2 || ok3 {
		t.Fatalf("entered %v %v %v, want two of three", ok1, ok2, ok3)
	}
	if _, ok := o.enter(other); !ok {
		t.Error("another agent was refused")
	}
	first()
	if _, ok := o.enter(buildBot); !ok {
		t.Error("no room after a wait ended")
	}
}
